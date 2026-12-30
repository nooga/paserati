package modules

import (
	"context"
	"fmt"
	"io"
	"slices"
	"sort"
	"strings"
	"sync"
	"time"

	paseratiErrors "github.com/nooga/paserati/pkg/errors"
	"github.com/nooga/paserati/pkg/lexer"
	"github.com/nooga/paserati/pkg/parser"
	"github.com/nooga/paserati/pkg/source"
	"github.com/nooga/paserati/pkg/types"
	"github.com/nooga/paserati/pkg/vm"
)

const moduleLoaderDebug = false

func debugPrintf(format string, args ...interface{}) {
	if moduleLoaderDebug {
		fmt.Printf(format, args...)
	}
}

// applyCompilerExports records the just-compiled module's exports and
// re-syncs the VM's global-name lookup with the shared heap allocator.
//
// The re-sync closes a staleness gap (#107): VM.SyncGlobalNames is otherwise
// only called once, right after the entry module's own compile finishes, so
// a name a lazily-compiled dependency module registers into the shared heap
// allocator during *this* compile would stay invisible to name-existence
// checks keyed on the VM's copy (e.g. OpTypeofIdentifier) for the rest of
// the program. Every module compiler shares one heap allocator instance, so
// this compiler's own view of it already reflects every name registered so
// far, not just this module's.
func (ml *moduleLoader) applyCompilerExports(record *ModuleRecord, moduleCompiler Compiler) {
	exportGlobalIndices := moduleCompiler.GetExportGlobalIndices()
	exportIndices := make(map[string]uint16, len(exportGlobalIndices))
	for name, idx := range exportGlobalIndices {
		exportIndices[name] = uint16(idx)
	}
	record.ExportIndices = exportIndices
	record.ReExports = moduleCompiler.GetReExports()

	if ml.vmInstance != nil {
		ml.vmInstance.SyncGlobalNames(moduleCompiler.GetAllGlobalNames())
	}
}

// moduleLoader implements ModuleLoader interface
type moduleLoader struct {
	resolvers []ModuleResolver
	registry  ModuleRegistry
	config    *LoaderConfig

	// Parallel processing components
	workerPool  ParseWorkerPool
	parseQueue  *parseQueue
	depAnalyzer DependencyAnalyzer

	// Type checking and compilation
	checkerFactory  func() TypeChecker
	compilerFactory func() Compiler
	// parserOptions configures each parser the loader creates (nil: none).
	parserOptions func(*parser.Parser)

	// VM instance for native module initialization
	vmInstance *vm.VM

	// ahead parses modules in the background (EnableParseAhead); resolveMu
	// keeps the resolvers that are not ConcurrentResolvers to one call at a
	// time.
	ahead     *parseAhead
	resolveMu sync.Mutex

	// loadDepth counts the loadModuleSequential calls in progress; declaring
	// counts the modules being declared ahead of their turn (DeclareModule).
	// A module first loaded while one is declared is only declared too, and
	// its check finishes, in order, once the outermost load returns
	// (deferredChecks): checked there and then, it would see the cycle's
	// modules before any of them has declared what it exports.
	loadDepth      int
	declaring      int
	deferredChecks []*ModuleRecord
	// paused are the modules declared ahead of their turn whose checks have
	// not finished; undeclared counts the modules being checked in their
	// turn whose declarations are not in place yet (see SettleDeclared).
	paused     []*ModuleRecord
	undeclared int

	// ambient answers non-relative specifiers that an ambient module
	// declaration names (`declare module "fs" { ... }` in @types/node)
	// before the resolvers are tried, as tsc does (SetAmbientModules).
	ambient func(specifier string) map[string]types.Type
	// ambientFiles indexes which referenced file declares each ambient
	// module, so a module a file not checked yet declares can be checked on
	// first import (@types/node's child_process imports "node:net").
	ambientFiles map[string]ambientFile

	// attributes are the import attributes of the requests of the modules
	// loaded so far, for lookups that do not name them (NoteImports).
	attributes map[string]map[string]string
	// refused holds the ImportErrors of the load going on, and failed says
	// that a module failed to load; RetryFailed forgets both. refused is
	// guarded by mutex.
	refused map[string]error
	failed  bool

	// State
	mutex       sync.RWMutex
	initialized bool
}

// SetAmbientModules installs the lookup for ambient module declarations.
func (ml *moduleLoader) SetAmbientModules(lookup func(specifier string) map[string]types.Type) {
	ml.ambient = lookup
}

// ambientFile is a file that declares an ambient module, as referenced.
type ambientFile struct{ spec, from string }

// indexAmbientModules records which of refs, the files a file references,
// declare which ambient modules.
func (ml *moduleLoader) indexAmbientModules(refs []string, from string) {
	if ml.ambient == nil {
		return
	}
	for _, ref := range refs {
		resolved, err := ml.resolveModule(ref, from)
		if err != nil || resolved.Source == nil {
			continue
		}
		content, err := io.ReadAll(resolved.Source)
		_ = resolved.Source.Close()
		if err != nil {
			continue
		}
		for _, name := range AmbientModuleNames(string(content)) {
			if ml.ambientFiles == nil {
				ml.ambientFiles = map[string]ambientFile{}
			}
			if _, seen := ml.ambientFiles[name]; !seen {
				ml.ambientFiles[name] = ambientFile{spec: ref, from: from}
			}
		}
	}
}

// ambientRecord is the module record of an ambient module declaration, or
// nil. It is built afresh on each lookup: later declaration files may add
// to the module.
func (ml *moduleLoader) ambientRecord(specifier string) *ModuleRecord {
	if ml.ambient == nil || specifier == "" || strings.HasPrefix(specifier, ".") || strings.HasPrefix(specifier, "/") {
		return nil
	}
	exports := ml.ambient(specifier)
	if exports == nil {
		file, ok := ml.ambientFiles[specifier]
		if !ok {
			return nil
		}
		// Check the file that declares it now. A file already loading
		// (a cycle) comes back as is.
		delete(ml.ambientFiles, specifier)
		if _, err := ml.loadModuleSequential(file.spec, file.from); err != nil {
			return nil
		}
		if exports = ml.ambient(specifier); exports == nil {
			return nil
		}
	}
	return &ModuleRecord{
		Specifier:    specifier,
		ResolvedPath: "ambient:" + specifier,
		State:        ModuleCompiled,
		LoadTime:     time.Now(),
		Exports:      exports,
	}
}

// NewModuleLoader creates a new module loader
func NewModuleLoader(config *LoaderConfig, resolvers ...ModuleResolver) ModuleLoader {
	if config == nil {
		config = DefaultLoaderConfig()
	}

	// Sort resolvers by priority (lower = higher priority)
	sort.Slice(resolvers, func(i, j int) bool {
		return resolvers[i].Priority() < resolvers[j].Priority()
	})

	return &moduleLoader{
		resolvers:   resolvers,
		registry:    NewRegistry(config),
		config:      config,
		depAnalyzer: NewDependencyAnalyzer(),
	}
}

// LoadModule loads a module using sequential processing
func (ml *moduleLoader) LoadModule(specifier string, fromPath string) (vm.ModuleRecord, error) {
	debugPrintf("// [ModuleLoader] LoadModule called: %s from %s\n", specifier, fromPath)
	// Use sequential loading for now
	result, err := ml.loadModuleSequential(specifier, fromPath)
	debugPrintf("// [ModuleLoader] LoadModule finished: %s, error=%v\n", specifier, err)
	return result, err
}

// LoadModuleParallel loads a module using parallel processing
func (ml *moduleLoader) LoadModuleParallel(specifier string, fromPath string) (vm.ModuleRecord, error) {
	ml.mutex.Lock()
	if !ml.initialized {
		err := ml.initializeParallelComponents()
		if err != nil {
			ml.mutex.Unlock()
			return nil, fmt.Errorf("failed to initialize parallel components: %w", err)
		}
		ml.initialized = true
	}
	ml.mutex.Unlock()

	// Start the parallel loading process
	return ml.loadModuleParallelImpl(specifier, fromPath)
}

// loadModuleSequential implements sequential module loading. The specifier
// may also be a resolved path, and is imported with whatever attributes the
// module at fromPath names.
func (ml *moduleLoader) loadModuleSequential(specifier string, fromPath string) (vm.ModuleRecord, error) {
	return ml.loadRequest(ml.requestFor(specifier, fromPath), false)
}

// loadRequest loads the module req asks for. Unless exact, a specifier that
// is the resolved path of a loaded module names that module.
func (ml *moduleLoader) loadRequest(req ImportRequest, exact bool) (vm.ModuleRecord, error) {
	record, err := ml.loadRequested(req, exact)
	if record != nil && record.GetError() != nil {
		ml.failed = true
	}
	return record, err
}

func (ml *moduleLoader) loadRequested(req ImportRequest, exact bool) (vm.ModuleRecord, error) {
	specifier, fromPath := req.Specifier, req.Referrer
	debugPrintf("// [ModuleLoader] loadRequest START: %s from %s\n", specifier, fromPath)

	// Check if this is a JSON module, by attribute or by file extension
	moduleType, hasType := req.Attributes["type"]
	if moduleType == "json" {
		return ml.loadJSONRequest(req, exact)
	}
	if strings.HasSuffix(specifier, ".json") && !hasType && ml.cachedRequest(req, exact) == nil {
		// A declaration file for the JSON file ("data.d.json.ts", which a
		// type resolver prefers) is loaded as a module instead.
		res, err := ml.resolveRequest(req)
		if res != nil && res.Source != nil {
			_ = res.Source.Close()
		}
		if err != nil || strings.HasSuffix(res.ResolvedPath, ".json") {
			debugPrintf("// [ModuleLoader] Detected .json extension, routing to loadJSONModule: %s\n", specifier)
			return ml.loadJSONRequest(req, exact)
		}
	}

	if rec := ml.ambientRecord(specifier); rec != nil {
		return rec, nil
	}

	cacheKey := requestKey(req)
	if cachedRecord := ml.cachedRequest(req, exact); cachedRecord != nil {
		if moduleLoaderDebug {
			debugPrintf("// [ModuleLoader] Returning cached module: %s (has error: %v)\n", specifier, cachedRecord.GetError() != nil)
		}
		return cachedRecord, nil
	}

	// Resolve the module
	resolved, err := ml.resolveRequest(req)
	if err != nil {
		// A relative specifier no file answers can still match a pattern
		// ambient module (`declare module "*!text"`), as in tsc.
		if ml.ambient != nil && (strings.HasPrefix(specifier, ".") || strings.HasPrefix(specifier, "/")) {
			if exports := ml.ambient(specifier); exports != nil {
				return &ModuleRecord{Specifier: specifier, ResolvedPath: "ambient:" + specifier, State: ModuleCompiled, LoadTime: time.Now(), Exports: exports}, nil
			}
		}
		return nil, err
	}

	// Specifier aliases (fs vs node:fs) share one record keyed by resolved path.
	if resolved.ResolvedPath != "" {
		if existing := ml.registry.GetByResolvedPath(resolved.ResolvedPath); existing != nil {
			if resolved.Source != nil {
				_ = resolved.Source.Close()
			}
			ml.registry.Set(cacheKey, existing)
			debugPrintf("// [ModuleLoader] Aliased specifier %s -> existing %s\n", specifier, resolved.ResolvedPath)
			return existing, nil
		}
	}

	ml.loadDepth++
	defer func() {
		if ml.loadDepth--; ml.loadDepth == 0 && ml.declaring == 0 {
			ml.finishDeferredChecks()
		}
	}()

	// Create module record
	record := &ModuleRecord{
		Specifier:    specifier,
		ResolvedPath: resolved.ResolvedPath,
		State:        ModuleResolved,
		LoadTime:     time.Now(),
	}

	// Store in registry
	debugPrintf("// [ModuleLoader] Storing in registry: specifier=%s, resolvedPath=%s\n", specifier, record.ResolvedPath)
	ml.registry.Set(cacheKey, record)

	// Actually parse the module
	err = ml.parseModuleSequential(record, resolved)
	if err != nil {
		record.Error = err
		record.State = ModuleError
		debugPrintf("// [ModuleLoader] loadModuleSequential EARLY RETURN (parse error): %s - %v\n", specifier, err)
		return record, nil // Return record with error, don't fail completely
	}

	if ml.ahead != nil {
		ml.ahead.startImportsOf(record)
	}

	// Files and type packages named by triple-slash directives load (and
	// are checked) first: their declarations are often global (@types/node's
	// index is nothing but `/// <reference path="..." />` lines).
	if record.Source != nil {
		refs := TripleSlashReferences(record.Source.Content)
		ml.indexAmbientModules(refs, record.ResolvedPath)
		for _, ref := range refs {
			if _, err := ml.loadModuleSequential(ref, record.ResolvedPath); err != nil {
				debugPrintf("// [ModuleLoader] reference %q from %s: %v\n", ref, record.ResolvedPath, err)
			}
		}
	}

	// Extract and load dependencies before type checking
	debugPrintf("// [ModuleLoader] About to extract imports for: %s (AST=%v)\n", specifier, record.AST != nil)
	importSpecs := extractImportSpecs(record.AST)
	ml.noteImports(importSpecs, record.ResolvedPath)
	if moduleLoaderDebug {
		debugPrintf("// [ModuleLoader] Found %d import specs in %s\n", len(importSpecs), record.ResolvedPath)
	}

	// Load dependencies recursively
	for _, importSpec := range importSpecs {
		debugPrintf("// [ModuleLoader] Loading dependency: %s from %s\n", importSpec.ModulePath, record.ResolvedPath)
		debugPrintf("// [ModuleLoader] About to make recursive call for dependency\n")

		_, err := ml.loadRequest(ImportRequest{
			Specifier:  importSpec.ModulePath,
			Referrer:   record.ResolvedPath,
			Attributes: importSpec.Attributes,
		}, true)
		if err != nil {
			debugPrintf("// [ModuleLoader] Failed to load dependency %s: %v\n", importSpec.ModulePath, err)
			// Continue with other dependencies rather than failing completely
		} else {
			debugPrintf("// [ModuleLoader] Successfully loaded dependency: %s\n", importSpec.ModulePath)
		}
	}

	debugPrintf("// [ModuleLoader] Finished loading dependencies for: %s\n", specifier)

	if ml.declaring > 0 && ml.checkerFactory != nil && !ml.config.SkipTypeCheck {
		if ml.DeclareModule(record); record.declared != nil {
			ml.deferredChecks = append(ml.deferredChecks, record)
			return record, nil
		}
	}
	// What this module imports is checked before it.
	if ml.declaring == 0 {
		ml.finishDeferredChecks()
	}
	return ml.checkAndCompile(record, specifier)
}

// typeOnlyExports asks a checker which exports are type-only.
func typeOnlyExports(c TypeChecker) map[string]string {
	if p, ok := c.(TypeOnlyExportsProvider); ok {
		return p.TypeOnlyExports()
	}
	return nil
}

// check type-checks a module. The checker may not cope with the partial AST
// of a module checked despite syntax errors; its parse errors are then all
// that is reported.
func (ml *moduleLoader) check(record *ModuleRecord, c TypeChecker) (errs []paseratiErrors.PaseratiError) {
	if len(record.parseDiagnostics) > 0 {
		defer func() {
			if r := recover(); r != nil {
				errs = nil
			}
		}()
	}
	return c.Check(record.AST)
}

// finishDeferredChecks checks the modules whose check waited for the load
// that declared them to return (see deferredChecks).
func (ml *moduleLoader) finishDeferredChecks() {
	for len(ml.deferredChecks) > 0 {
		record := ml.deferredChecks[0]
		ml.deferredChecks = ml.deferredChecks[1:]
		ml.loadDepth++
		_, _ = ml.checkAndCompile(record, record.Specifier)
		ml.loadDepth--
	}
}

// checkAndCompile type checks and compiles record, whose dependencies are
// loaded.
func (ml *moduleLoader) checkAndCompile(record *ModuleRecord, specifier string) (vm.ModuleRecord, error) {
	// Add type checking and compilation to sequential loading
	debugPrintf("// [ModuleLoader] Sequential loading checkerFactory: %v, compilerFactory: %v\n",
		ml.checkerFactory != nil, ml.compilerFactory != nil)
	if ml.checkerFactory != nil && !ml.config.SkipTypeCheck {
		// Type check the module
		record.State = ModuleChecking
		record.CheckTime = time.Now()

		var moduleChecker TypeChecker
		var checkErrors []paseratiErrors.PaseratiError
		if d := record.declared; d != nil {
			// Declared ahead of its turn (an import cycle): finish it.
			record.declared = nil
			ml.paused = slices.DeleteFunc(ml.paused, func(r *ModuleRecord) bool { return r == record })
			moduleChecker = d.checker
			checkErrors = d.finish()
		} else {
			moduleChecker = ml.checkerFactory()
			moduleChecker.EnableModuleMode(record.ResolvedPath, ml)
			exposeEarlyExports(record, moduleChecker)
			undeclared := ml.undeclared
			ml.undeclared++
			checkErrors = ml.check(record, moduleChecker)
			ml.undeclared = undeclared // also if the check gave up early
		}
		record.EarlyExport, record.EarlyExportNames = nil, nil
		if parseErrs := record.parseDiagnostics; len(parseErrs) > 0 {
			record.parseDiagnostics = nil
			record.Diagnostics = append(append([]paseratiErrors.PaseratiError{}, parseErrs...), checkErrors...)
			// A module with syntax errors is reported, never compiled.
			record.State = ModuleError
			record.Error = paseratiErrors.NewPositionedError("parsing failed", parseErrs[0])
			if moduleChecker.IsModuleMode() && !record.isNative {
				record.Exports = moduleChecker.GetModuleExports()
				record.TypeOnlyExports = typeOnlyExports(moduleChecker)
			}
			return record, nil
		}
		record.Diagnostics = checkErrors

		// Always extract exported types, even if type checking had errors.
		// The checker registers exports during its passes regardless of errors,
		// and importing modules need these types to resolve cross-module references.
		if moduleChecker.IsModuleMode() {
			// Skip type extraction for native modules - they already have their exports set
			if !record.isNative {
				record.Exports = moduleChecker.GetModuleExports()
				record.TypeOnlyExports = typeOnlyExports(moduleChecker)
				for name, typ := range record.Exports {
					if moduleLoaderDebug {
						debugPrintf("// [ModuleLoader]   Export '%s': %s\n", name, typ.String())
					}
				}
			} else {
				if moduleLoaderDebug {
					debugPrintf("// [ModuleLoader] Skipping export extraction for native module %s (already has %d exports)\n", record.ResolvedPath, len(record.Exports))
				}
			}
		}

		// If type checking failed and we're not ignoring errors, still allow compilation
		// but store the error for later reporting
		if len(checkErrors) > 0 && !ml.config.IgnoreTypeErrors {
			record.Error = paseratiErrors.NewPositionedError("type checking failed", checkErrors[0])
			record.State = ModuleError
			if moduleLoaderDebug {
				debugPrintf("// [ModuleLoader] Type check error in %s (exports still extracted): %s\n", specifier, checkErrors[0].Error())
			}
			return record, nil
		}

		// Compile the module
		if ml.compilerFactory != nil {
			debugPrintf("// [ModuleLoader] Starting compilation for module: %s\n", record.ResolvedPath)
			record.State = ModuleCompiling
			record.CompileTime = time.Now()

			moduleCompiler := ml.compilerFactory()
			moduleCompiler.EnableModuleMode(record.ResolvedPath, ml)
			moduleCompiler.SetChecker(moduleChecker)

			chunk, compileErrors := moduleCompiler.Compile(record.AST)
			if len(compileErrors) > 0 {
				if moduleLoaderDebug {
					debugPrintf("// [ModuleLoader] Compilation error: %s\n", compileErrors[0].Error())
				}
				record.Error = paseratiErrors.NewPositionedError("compilation failed", compileErrors[0])
				record.State = ModuleError
				return record, nil
			}

			if chunk == nil {
				record.Error = fmt.Errorf("compilation returned nil chunk")
				record.State = ModuleError
				return record, nil
			}

			// Type assert to vm.Chunk
			vmChunk, ok := chunk.(*vm.Chunk)
			if !ok {
				record.Error = fmt.Errorf("compilation returned invalid chunk type")
				record.State = ModuleError
				return record, nil
			}

			record.CompiledChunk = vmChunk

			vmChunk.Compact()

			ml.applyCompilerExports(record, moduleCompiler)

			record.ReleaseSyntax(moduleCompiler)
			if moduleLoaderDebug {
				debugPrintf("// [ModuleLoader] Stored %d export indices for module: %s\n", len(record.ExportIndices), record.ResolvedPath)
			}
		}
		record.State = ModuleCompiled
	} else if ml.config.SkipTypeCheck && ml.compilerFactory != nil {
		// Skip type checking but still compile (pure JS mode)
		debugPrintf("// [ModuleLoader] Skipping type check, starting compilation for module: %s\n", record.ResolvedPath)
		record.State = ModuleCompiling
		record.CompileTime = time.Now()

		moduleCompiler := ml.compilerFactory()
		moduleCompiler.EnableModuleMode(record.ResolvedPath, ml)
		moduleCompiler.SetSkipTypeCheck(true)

		chunk, compileErrors := moduleCompiler.Compile(record.AST)
		if len(compileErrors) > 0 {
			if moduleLoaderDebug {
				debugPrintf("// [ModuleLoader] Compilation error: %s\n", compileErrors[0].Error())
			}
			record.Error = paseratiErrors.NewPositionedError("compilation failed", compileErrors[0])
			record.State = ModuleError
			return record, nil
		}

		if chunk == nil {
			record.Error = fmt.Errorf("compilation returned nil chunk")
			record.State = ModuleError
			return record, nil
		}

		// Type assert to vm.Chunk
		vmChunk, ok := chunk.(*vm.Chunk)
		if !ok {
			record.Error = fmt.Errorf("compilation returned invalid chunk type")
			record.State = ModuleError
			return record, nil
		}

		record.CompiledChunk = vmChunk

		vmChunk.Compact()

		ml.applyCompilerExports(record, moduleCompiler)

		record.ReleaseSyntax(moduleCompiler)
		if moduleLoaderDebug {
			debugPrintf("// [ModuleLoader] Stored %d export indices for module: %s\n", len(record.ExportIndices), record.ResolvedPath)
		}
		record.State = ModuleCompiled
	} else {
		// No checker factory, just mark as parsed
		record.State = ModuleLoaded
	}

	record.CompleteTime = time.Now()
	debugPrintf("// [ModuleLoader] loadModuleSequential END: %s (state=%v)\n", specifier, record.State)
	return record, nil
}

// cachedRequest returns the module loaded for req before, if any. The key
// includes the importer: the same relative specifier text names different
// files from different directories (#183).
func (ml *moduleLoader) cachedRequest(req ImportRequest, exact bool) *ModuleRecord {
	key := requestKey(req)
	if record := ml.registry.Get(key); record != nil {
		return record
	}
	if exact {
		return nil
	}
	// A specifier that is already a canonical resolved path (the compiler
	// emits those into bytecode, see Compiler.canonicalModulePath) maps
	// straight to its record without going through the resolvers.
	existing := ml.registry.GetByResolvedPath(req.Specifier)
	if existing != nil {
		ml.registry.Set(key, existing)
	}
	return existing
}

// loadJSONRequest is loadJSONModule as a vm.ModuleRecord.
func (ml *moduleLoader) loadJSONRequest(req ImportRequest, exact bool) (vm.ModuleRecord, error) {
	record, err := ml.loadJSONModule(req, exact)
	if record == nil {
		return nil, err
	}
	return record, err
}

// parseModuleSequential parses a single module synchronously
// loadJSONModule loads a JSON file as a module with a default export
func (ml *moduleLoader) loadJSONModule(req ImportRequest, exact bool) (*ModuleRecord, error) {
	debugPrintf("// [ModuleLoader] loadJSONModule START: %s from %s\n", req.Specifier, req.Referrer)

	if cachedRecord := ml.cachedRequest(req, exact); cachedRecord != nil {
		debugPrintf("// [ModuleLoader] Returning cached JSON module: %s\n", req.Specifier)
		return cachedRecord, nil
	}

	// Resolve the module
	resolved, err := ml.resolveRequest(req)
	if err != nil {
		return nil, err
	}
	cacheKey := requestKey(req)
	path := jsonModulePath(resolved.ResolvedPath)
	if existing := ml.registry.GetByResolvedPath(path); existing != nil {
		if resolved.Source != nil {
			_ = resolved.Source.Close()
		}
		ml.registry.Set(cacheKey, existing)
		return existing, nil
	}

	// Create module record
	record := &ModuleRecord{
		Specifier:    req.Specifier,
		ResolvedPath: path,
		State:        ModuleResolved,
		LoadTime:     time.Now(),
		IsJSON:       true, // Mark as JSON module
	}

	// Store in registry
	ml.registry.Set(cacheKey, record)

	// Read JSON content
	defer resolved.Source.Close()
	content := make([]byte, 0, 1024)
	buf := make([]byte, 512)
	for {
		n, err := resolved.Source.Read(buf)
		if n > 0 {
			content = append(content, buf[:n]...)
		}
		if err != nil {
			if err.Error() == "EOF" {
				break
			}
			record.Error = fmt.Errorf("failed to read JSON source: %w", err)
			record.State = ModuleError
			return record, nil
		}
	}

	// Store the source for reference
	record.Source = &source.SourceFile{
		Name:    resolved.ResolvedPath,
		Path:    resolved.ResolvedPath,
		Content: string(content),
	}

	// JSON modules are immediately ready - they don't need parsing/compilation
	// The JSONData will be set when the module is imported in the compiler
	record.State = ModuleCompiled
	debugPrintf("// [ModuleLoader] JSON module loaded: %s\n", req.Specifier)
	return record, nil
}

func (ml *moduleLoader) parseModuleSequential(record *ModuleRecord, resolved *ResolvedModule) error {
	debugPrintf("// [ModuleLoader] parseModuleSequential: %s\n", record.ResolvedPath)

	// Check if this is a native module - need to import the driver package functions
	// This is a temporary approach until we can restructure the imports
	if nativeModule := ml.checkForNativeModule(resolved.Source); nativeModule != nil {
		debugPrintf("// [ModuleLoader] Detected native module: %s\n", record.ResolvedPath)
		return ml.handleNativeModuleSource(record, nativeModule)
	}

	if ml.ahead != nil {
		if p := ml.ahead.take(resolved.ResolvedPath); p != nil {
			_ = resolved.Source.Close()
			if p.readErr != nil {
				return p.readErr
			}
			record.Source = p.source
			return ml.takeParse(record, p.program, p.errs)
		}
	}

	// Read the source content
	defer resolved.Source.Close()

	content := make([]byte, 0, 1024)
	buf := make([]byte, 512)
	for {
		n, err := resolved.Source.Read(buf)
		if n > 0 {
			content = append(content, buf[:n]...)
		}
		if err != nil {
			if err.Error() == "EOF" {
				break
			}
			return fmt.Errorf("failed to read source: %w", err)
		}
	}

	// Create source file using the real source package
	sourceFile := &source.SourceFile{
		Name:    resolved.ResolvedPath,
		Path:    resolved.ResolvedPath,
		Content: string(content),
	}

	program, parseErrs := ml.newParser(sourceFile).ParseProgram()
	record.Source = sourceFile
	return ml.takeParse(record, program, parseErrs)
}

// loadModuleParallelImpl implements parallel module loading
func (ml *moduleLoader) loadModuleParallelImpl(specifier string, fromPath string) (*ModuleRecord, error) {
	debugPrintf("// [ModuleLoader] Starting parallel load for: %s from %s\n", specifier, fromPath)

	// Initialize parse queue and start discovery
	ml.parseQueue = NewParseQueue(ml.config.JobBufferSize)

	// Create context for the loading operation
	ctx, cancel := context.WithTimeout(context.Background(), ml.config.ResolveTimeout)
	defer cancel()

	debugPrintf("// [ModuleLoader] Starting worker pool with %d workers\n", ml.config.NumWorkers)

	// Start the worker pool
	err := ml.workerPool.Start(ctx, ml.config.NumWorkers)
	if err != nil {
		return nil, fmt.Errorf("failed to start worker pool: %w", err)
	}
	defer func() {
		shutdownCtx, shutdownCancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer shutdownCancel()
		_ = ml.workerPool.Shutdown(shutdownCtx)
	}()

	// Queue the entry point for parsing
	debugPrintf("// [ModuleLoader] Creating parse job for entry point\n")
	entryJob, err := ml.createParseJob(specifier, fromPath, 0)
	if err != nil {
		debugPrintf("// [ModuleLoader] Failed to create parse job: %v\n", err)
		return nil, err
	}
	debugPrintf("// [ModuleLoader] Created parse job for: %s\n", entryJob.ModulePath)

	// Mark the entry point as discovered
	ml.depAnalyzer.MarkDiscovered(entryJob.ModulePath)

	err = ml.parseQueue.Enqueue(entryJob)
	if err != nil {
		return nil, fmt.Errorf("failed to enqueue entry point: %w", err)
	}

	// Mark as in-flight before submitting to worker pool
	ml.parseQueue.MarkInFlight(entryJob.ModulePath)

	// Submit initial job to worker pool
	debugPrintf("// [ModuleLoader] Submitting entry job to worker pool\n")
	err = ml.workerPool.Submit(entryJob)
	if err != nil {
		debugPrintf("// [ModuleLoader] Failed to submit job: %v\n", err)
		return nil, fmt.Errorf("failed to submit initial job: %w", err)
	}
	debugPrintf("// [ModuleLoader] Job submitted successfully\n")

	// Main processing loop
	debugPrintf("// [ModuleLoader] Entering main processing loop\n")
	for !ml.parseQueue.IsEmpty() || ml.workerPool.HasActiveJobs() {
		if moduleLoaderDebug {
			debugPrintf("// [ModuleLoader] Loop: queue empty=%v, active jobs=%v\n", ml.parseQueue.IsEmpty(), ml.workerPool.HasActiveJobs())
		}
		select {
		case result := <-ml.workerPool.Results():
			debugPrintf("// [ModuleLoader] Received result for: %s\n", result.ModulePath)
			err := ml.processParseResult(result)
			if err != nil {
				debugPrintf("// [ModuleLoader] Error processing result: %v\n", err)
				return nil, err
			}
			debugPrintf("// [ModuleLoader] Processed result successfully\n")

		case err := <-ml.workerPool.Errors():
			return nil, fmt.Errorf("worker error: %w", err)

		case <-ctx.Done():
			return nil, ctx.Err()
		}

		// Safety check: if no new dependencies are discovered, break the loop
		// This prevents infinite waiting when there are no more jobs to process
		if ml.parseQueue.IsEmpty() && !ml.workerPool.HasActiveJobs() {
			break
		}
	}

	// After parallel parsing is complete, perform dependency-ordered type checking
	entryModule, err := ml.performDependencyOrderedTypeChecking(specifier)
	if err != nil {
		return nil, fmt.Errorf("type checking failed: %w", err)
	}

	return entryModule, nil
}

// resolveModule resolves a module specifier using the resolver chain
func (ml *moduleLoader) resolveModule(specifier string, fromPath string) (*ResolvedModule, error) {
	return ml.resolveRequest(ml.requestFor(specifier, fromPath))
}

// createParseJob creates a parse job for a module
func (ml *moduleLoader) createParseJob(specifier string, fromPath string, priority int) (*ParseJob, error) {
	// Resolve the module
	resolved, err := ml.resolveModule(specifier, fromPath)
	if err != nil {
		return nil, err
	}

	// Read the source content
	defer resolved.Source.Close()

	content := make([]byte, 0, 1024)
	buf := make([]byte, 512)
	for {
		n, err := resolved.Source.Read(buf)
		if n > 0 {
			content = append(content, buf[:n]...)
		}
		if err != nil {
			if err.Error() == "EOF" {
				break
			}
			return nil, fmt.Errorf("failed to read source: %w", err)
		}
	}

	// Create source file using the real source package
	sourceFile := &source.SourceFile{
		Name:    resolved.ResolvedPath,
		Path:    resolved.ResolvedPath,
		Content: string(content),
	}

	return &ParseJob{
		ModulePath: resolved.ResolvedPath,
		Source:     sourceFile,
		Priority:   priority,
		Timestamp:  time.Now(),
	}, nil
}

// processParseResult processes a parse result and queues dependencies
func (ml *moduleLoader) processParseResult(result *ParseResult) error {
	// Mark as completed in queue
	ml.parseQueue.MarkCompleted(result.ModulePath, result)

	// Update registry
	ml.registry.SetParsed(result.ModulePath, result)

	// Mark as parsed in dependency analyzer
	ml.depAnalyzer.MarkParsed(result.ModulePath, result)

	if result.Error != nil {
		return nil // Don't process dependencies if parsing failed
	}

	// Queue dependencies for parsing
	for _, importSpec := range result.ImportSpecs {
		if !ml.depAnalyzer.IsDiscovered(importSpec.ModulePath) {
			ml.depAnalyzer.MarkDiscovered(importSpec.ModulePath)

			// Calculate priority for dependency
			priority := ml.calculatePriority(importSpec.ModulePath, result.ModulePath)

			// Create and queue parse job
			job, err := ml.createParseJob(importSpec.ModulePath, result.ModulePath, priority)
			if err != nil {
				// Log error but continue with other dependencies
				continue
			}

			err = ml.parseQueue.Enqueue(job)
			if err != nil {
				continue
			}

			// Submit to worker pool
			err = ml.workerPool.Submit(job)
			if err != nil {
				continue
			}

			// Add dependency relationship
			ml.depAnalyzer.AddDependency(result.ModulePath, importSpec.ModulePath)
		}
	}

	return nil
}

// calculatePriority calculates the priority for a module
func (ml *moduleLoader) calculatePriority(modulePath, dependentPath string) int {
	depth := ml.depAnalyzer.GetDependencyDepth(modulePath)
	importCount := ml.depAnalyzer.GetImportCount(modulePath)

	// Base priority from depth
	priority := depth * 10

	// Boost priority for frequently imported modules
	frequencyBoost := max(0, 5-importCount)
	priority -= frequencyBoost

	// Ensure minimum priority of 1
	if priority < 1 {
		priority = 1
	}

	return priority
}

// initializeParallelComponents initializes the parallel processing components
func (ml *moduleLoader) initializeParallelComponents() error {
	// Initialize worker pool
	ml.workerPool = NewWorkerPool(ml.config)

	return nil
}

// SetParserOptions sets a function that configures every parser the loader
// creates; nil restores the defaults.
func (ml *moduleLoader) SetParserOptions(configure func(*parser.Parser)) {
	ml.mutex.Lock()
	defer ml.mutex.Unlock()
	ml.parserOptions = configure
}

// SetCheckerFactory sets the factory function for creating type checkers
func (ml *moduleLoader) SetCheckerFactory(factory func() TypeChecker) {
	ml.mutex.Lock()
	defer ml.mutex.Unlock()

	ml.checkerFactory = factory
}

// SetCompilerFactory sets the factory function for creating compilers
func (ml *moduleLoader) SetCompilerFactory(factory func() Compiler) {
	ml.mutex.Lock()
	defer ml.mutex.Unlock()

	ml.compilerFactory = factory
}

// SetVMInstance sets the VM instance for native module initialization
func (ml *moduleLoader) SetVMInstance(vm *vm.VM) {
	ml.mutex.Lock()
	defer ml.mutex.Unlock()

	ml.vmInstance = vm
}

// SetParseOptions sets LoaderConfig.ConfigureParser and
// LoaderConfig.CheckAfterParseErrors.
func (ml *moduleLoader) SetParseOptions(configure func(*parser.Parser), checkAfterParseErrors bool) {
	ml.config.ConfigureParser = configure
	ml.config.CheckAfterParseErrors = checkAfterParseErrors
}

// newParser creates a parser for a module's source, configured as the
// loader's config says.
func (ml *moduleLoader) newParser(src *source.SourceFile) *parser.Parser {
	p := parser.NewParser(lexer.NewLexerWithSource(src))
	if ml.config.ConfigureParser != nil {
		ml.config.ConfigureParser(p)
	}
	return p
}

// takeParse stores a module's parse in its record. A parse with errors fails
// the load, unless the module is to be checked despite them.
func (ml *moduleLoader) takeParse(record *ModuleRecord, program *parser.Program, errs []paseratiErrors.PaseratiError) error {
	if len(errs) > 0 {
		if ml.config.CheckAfterParseErrors && program != nil {
			record.AST = program
			record.parseDiagnostics = errs
			return nil
		}
		record.Diagnostics = errs
		return paseratiErrors.NewPositionedError("parsing failed", errs[0])
	}
	record.AST = program
	return nil
}

// SetIgnoreTypeErrors sets whether type errors should be ignored during module loading
func (ml *moduleLoader) SetIgnoreTypeErrors(ignore bool) {
	ml.mutex.Lock()
	defer ml.mutex.Unlock()

	ml.config.IgnoreTypeErrors = ignore
}

// SetSkipTypeCheck sets whether to completely skip type checking during module loading
func (ml *moduleLoader) SetSkipTypeCheck(skip bool) {
	ml.mutex.Lock()
	defer ml.mutex.Unlock()

	ml.config.SkipTypeCheck = skip
}

// AddResolver adds a module resolver to the chain
func (ml *moduleLoader) AddResolver(resolver ModuleResolver) {
	ml.mutex.Lock()
	defer ml.mutex.Unlock()

	ml.resolvers = append(ml.resolvers, resolver)

	// Re-sort by priority
	sort.Slice(ml.resolvers, func(i, j int) bool {
		return ml.resolvers[i].Priority() < ml.resolvers[j].Priority()
	})
}

// GetModule retrieves a cached module record for specifier as imported from
// fromPath, without loading it. Falls back to treating specifier as a
// resolved path, so callers holding a canonical path can look up by it.
func (ml *moduleLoader) GetModule(specifier, fromPath string) *ModuleRecord {
	if rec := ml.ambientRecord(specifier); rec != nil {
		return rec
	}
	if record := ml.registry.Get(requestKey(ml.requestFor(specifier, fromPath))); record != nil {
		return record
	}
	return ml.registry.GetByResolvedPath(specifier)
}

// ClearCache clears the module cache
func (ml *moduleLoader) ClearCache() {
	ml.registry.Clear()
	ml.depAnalyzer.Clear()

	ml.mutex.Lock()
	defer ml.mutex.Unlock()

	if ml.parseQueue != nil {
		ml.parseQueue.Clear()
	}
}

// GetStats returns loader statistics
func (ml *moduleLoader) GetStats() LoaderStats {
	stats := LoaderStats{
		Registry: ml.registry.GetStats(),
	}

	if ml.workerPool != nil {
		stats.WorkerPool = ml.workerPool.GetStats()
	}

	// Calculate average load time
	registryStats := ml.registry.GetStats()
	if registryStats.LoadedModules > 0 {
		// This is a rough approximation - would need to track actual load times
		stats.AverageLoadTime = time.Duration(registryStats.LoadedModules) * time.Millisecond
	}

	return stats
}

// GetDependencyStats returns dependency analysis statistics
func (ml *moduleLoader) GetDependencyStats() DependencyStats {
	if da, ok := ml.depAnalyzer.(*dependencyAnalyzer); ok {
		return da.GetStats()
	}
	return DependencyStats{}
}

// performDependencyOrderedTypeChecking performs type checking in dependency order
// after all modules have been parsed in parallel
func (ml *moduleLoader) performDependencyOrderedTypeChecking(entryPoint string) (*ModuleRecord, error) {
	// Get the topologically sorted list of modules for type checking
	checkingOrder, err := ml.depAnalyzer.GetTopologicalOrder()
	if err != nil {
		return nil, fmt.Errorf("failed to determine type checking order: %w", err)
	}

	// Perform type checking in dependency order
	for _, modulePath := range checkingOrder {
		record := ml.registry.Get(modulePath)
		if record == nil {
			continue // Skip modules that weren't loaded
		}

		if record.Error != nil {
			continue // Skip modules that failed to parse
		}

		// Skip if no checker factory is set and not skipping type check
		if ml.checkerFactory == nil && !ml.config.SkipTypeCheck {
			debugPrintf("// [ModuleLoader] No checker factory set, skipping type checking for %s\n", modulePath)
			record.State = ModuleLoaded
			record.CompleteTime = time.Now()
			continue
		}

		// Type check if not skipping
		var moduleChecker TypeChecker
		if !ml.config.SkipTypeCheck && ml.checkerFactory != nil {
			// Create a new checker for this module
			moduleChecker = ml.checkerFactory()

			// Enable module mode with this loader
			moduleChecker.EnableModuleMode(modulePath, ml)

			// Perform type checking on this module
			errors := moduleChecker.Check(record.AST)
			record.Diagnostics = errors
			if len(errors) > 0 && !ml.config.IgnoreTypeErrors {
				// Store the first error (can be enhanced to store all errors)
				record.Error = paseratiErrors.NewPositionedError("type checking failed", errors[0])
				record.State = ModuleError
				continue
			}

			// Extract exported types from the checked module
			if moduleChecker.IsModuleMode() {
				// Skip type extraction for native modules - they already have their exports set
				if !record.isNative {
					record.Exports = moduleChecker.GetModuleExports()
					if moduleLoaderDebug {
						debugPrintf("// [ModuleLoader] Extracted %d exports from %s\n", len(record.Exports), modulePath)
					}
				}
			}
		} else {
			debugPrintf("// [ModuleLoader] Skipping type check for %s (SkipTypeCheck=true)\n", modulePath)
		}

		// Phase 5: Compile the module to bytecode
		if ml.compilerFactory != nil {
			record.State = ModuleCompiling
			record.CompileTime = time.Now()

			// Create a compiler for this module
			moduleCompiler := ml.compilerFactory()
			moduleCompiler.EnableModuleMode(modulePath, ml)
			if moduleChecker != nil {
				moduleCompiler.SetChecker(moduleChecker)
			}
			if ml.config.SkipTypeCheck {
				moduleCompiler.SetSkipTypeCheck(true)
			}

			// Compile the module to bytecode
			chunk, compileErrors := moduleCompiler.Compile(record.AST)
			if len(compileErrors) > 0 {
				record.Error = paseratiErrors.NewPositionedError("compilation failed", compileErrors[0])
				record.State = ModuleError
				continue
			}

			if chunk == nil {
				record.Error = fmt.Errorf("compilation returned nil chunk")
				record.State = ModuleError
				continue
			}

			// Type assert to vm.Chunk
			vmChunk, ok := chunk.(*vm.Chunk)
			if !ok {
				record.Error = fmt.Errorf("compilation returned invalid chunk type")
				record.State = ModuleError
				continue
			}

			// Store the compiled chunk
			record.CompiledChunk = vmChunk
			vmChunk.Compact()

			ml.applyCompilerExports(record, moduleCompiler)

			record.ReleaseSyntax(moduleCompiler)

			debugPrintf("// [ModuleLoader] Module '%s' compiled successfully\n", modulePath)
		}

		record.State = ModuleCompiled
		record.CompleteTime = time.Now()
	}

	// Return the entry point module
	return ml.registry.Get(entryPoint), nil
}

// NativeModuleSource interface to detect native modules without circular imports
type NativeModuleSource interface {
	io.ReadCloser
	IsNativeModule() bool
	GetNativeModule() interface{}
}

// NativeModuleInterface provides access to native module functionality without importing driver
type NativeModuleInterface interface {
	GetName() string
	InitializeExports(vmInstance *vm.VM) map[string]vm.Value
	GetTypeExports() map[string]types.Type // Get type information for exports
}

// checkForNativeModule checks if the source is a native module
func (ml *moduleLoader) checkForNativeModule(source io.ReadCloser) NativeModuleInterface {
	debugPrintf("// [ModuleLoader] checkForNativeModule: Checking source type: %T\n", source)
	if nativeSource, ok := source.(NativeModuleSource); ok {
		if moduleLoaderDebug {
			debugPrintf("// [ModuleLoader] checkForNativeModule: Source is NativeModuleSource, IsNativeModule=%v\n", nativeSource.IsNativeModule())
		}
		if nativeSource.IsNativeModule() {
			nativeModuleInterface := nativeSource.GetNativeModule()
			debugPrintf("// [ModuleLoader] checkForNativeModule: Found native module: %T\n", nativeModuleInterface)
			if nativeModule, ok := nativeModuleInterface.(NativeModuleInterface); ok {
				return nativeModule
			} else {
				debugPrintf("// [ModuleLoader] checkForNativeModule: Native module doesn't implement NativeModuleInterface\n")
			}
		}
	} else {
		debugPrintf("// [ModuleLoader] checkForNativeModule: Source is NOT NativeModuleSource\n")
	}
	return nil
}

// handleNativeModuleSource processes a native module and populates the module record
func (ml *moduleLoader) handleNativeModuleSource(record *ModuleRecord, nativeModule NativeModuleInterface) error {
	if moduleLoaderDebug {
		debugPrintf("// [ModuleLoader] Processing native module: %s\n", nativeModule.GetName())
	}

	// Use the VM instance if available, otherwise create a temporary one
	vmInstance := ml.vmInstance
	if vmInstance == nil {
		debugPrintf("// [ModuleLoader] Warning: No VM instance set, creating temporary VM for native module\n")
		vmInstance = vm.NewVM()
	}

	// Initialize the native module to get runtime values and type information
	runtimeValues := nativeModule.InitializeExports(vmInstance)
	if moduleLoaderDebug {
		debugPrintf("// [ModuleLoader] Native module exported %d runtime values\n", len(runtimeValues))
	}

	// Get type information from the native module
	typeExports := nativeModule.GetTypeExports()
	if moduleLoaderDebug {
		debugPrintf("// [ModuleLoader] Native module has %d type exports\n", len(typeExports))
	}

	// Directly populate both type and runtime exports
	record.Exports = typeExports        // Type information for type checker
	record.ExportValues = runtimeValues // Runtime values for VM
	record.nativeModule = nativeModule  // Store native module reference
	record.isNative = true              // Mark as native module

	record.State = ModuleCompiled // Mark as compiled since no compilation needed

	// Create a simple AST to satisfy the module system requirements
	// This is just a placeholder since we don't need real parsing for native modules
	record.AST = &parser.Program{
		Statements: []parser.Statement{}, // Empty program is fine
	}

	// Create a synthetic source file for debugging purposes
	record.Source = &source.SourceFile{
		Name:    record.ResolvedPath,
		Path:    record.ResolvedPath,
		Content: fmt.Sprintf("// Native module: %s", nativeModule.GetName()),
	}

	debugPrintf("// [ModuleLoader] Native module processing complete\n")
	return nil
}

// Helper function for max
func max(a, b int) int {
	if a > b {
		return a
	}
	return b
}

// Modules returns every module record the loader has loaded, once each.
func (ml *moduleLoader) Modules() []*ModuleRecord {
	seen := map[*ModuleRecord]bool{}
	var out []*ModuleRecord
	for _, spec := range ml.registry.List() {
		if rec := ml.registry.Get(spec); rec != nil && !seen[rec] {
			seen[rec] = true
			out = append(out, rec)
		}
	}
	return out
}
