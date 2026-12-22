package modules

import (
	"context"
	"io/fs"

	"github.com/nooga/paserati/pkg/errors"
	"github.com/nooga/paserati/pkg/parser"
	"github.com/nooga/paserati/pkg/types"
	"github.com/nooga/paserati/pkg/vm"
)

// ModuleFS extends Go's standard io/fs interfaces for module loading
type ModuleFS interface {
	fs.FS
	fs.ReadFileFS // Required for reading module content
}

// WritableModuleFS extends ModuleFS for development scenarios where modules can be written
type WritableModuleFS interface {
	ModuleFS
	WriteFile(name string, data []byte, perm fs.FileMode) error
	MkdirAll(path string, perm fs.FileMode) error
}

// ModuleResolver resolves module specifiers to concrete modules
type ModuleResolver interface {
	// Name returns a human-readable name for this resolver
	Name() string

	// CanResolve returns true if this resolver can handle the given specifier
	CanResolve(specifier string) bool

	// Resolve attempts to resolve a module specifier to a concrete module
	// fromPath is the path of the module that is importing (for relative resolution)
	Resolve(specifier string, fromPath string) (*ResolvedModule, error)

	// Priority returns the priority of this resolver (lower = higher priority)
	Priority() int
}

// ConcurrentResolver is a ModuleResolver whose Resolve may be called from
// several goroutines at once. The loader serializes calls to any other
// resolver.
type ConcurrentResolver interface {
	ModuleResolver
	ConcurrentSafe() bool
}

// ModuleLoader is the main interface for loading modules
type ModuleLoader interface {
	// LoadModule loads a module and all its dependencies
	LoadModule(specifier string, fromPath string) (vm.ModuleRecord, error)

	// LoadImport loads the module an import asks for, telling requests with
	// different attributes apart. LoadModule stands for the attributes the
	// importer names (NoteImports).
	LoadImport(req ImportRequest) (vm.ModuleRecord, error)

	// NoteImports tells the loader about the imports of a module it did not
	// load itself.
	NoteImports(program *parser.Program, path string)

	// RetryFailed makes the modules that failed to load load again when next
	// requested.
	RetryFailed()

	// LoadModuleParallel loads a module using parallel processing
	LoadModuleParallel(specifier string, fromPath string) (vm.ModuleRecord, error)

	// AddResolver adds a module resolver to the chain
	AddResolver(resolver ModuleResolver)

	// SetCheckerFactory sets the factory function for creating type checkers
	SetCheckerFactory(factory func() TypeChecker)

	// SetCompilerFactory sets the factory function for creating compilers
	SetCompilerFactory(factory func() Compiler)

	// SetParserOptions sets a function that configures every parser the
	// loader creates (nil for the defaults), e.g. tsc's diagnostics mode
	// and the target for a type check.
	SetParserOptions(configure func(*parser.Parser))

	// Modules returns every module record loaded so far, once each.
	Modules() []*ModuleRecord

	// SetVMInstance sets the VM instance for native module initialization
	SetVMInstance(vm *vm.VM)

	// GetModule retrieves a cached module record for specifier as imported
	// from fromPath, without loading it. The importer matters: the same
	// relative specifier text names different files from different
	// directories. A specifier that is itself a resolved path is also found.
	GetModule(specifier, fromPath string) *ModuleRecord

	// ClearCache clears the module cache
	ClearCache()

	// GetStats returns loader statistics
	GetStats() LoaderStats

	// GetDependencyStats returns dependency analysis statistics
	GetDependencyStats() DependencyStats

	// SetIgnoreTypeErrors sets whether type errors should be ignored during module loading
	SetIgnoreTypeErrors(ignore bool)

	// SetSkipTypeCheck sets whether to completely skip type checking during module loading
	SetSkipTypeCheck(skip bool)

	// EnableParseAhead turns on parsing the modules a load will reach on
	// other cores ahead of the loader.
	EnableParseAhead()

	// ParseAhead starts parsing specifier, as imported from fromPath, and
	// its imports in the background, if parse-ahead is enabled.
	ParseAhead(specifier, fromPath string)

	// GlobalAugmentingModules waits for the parses ahead and returns the
	// paths of the parsed modules with a top-level `declare global`.
	GlobalAugmentingModules() []string

	// SetAmbientModules installs the lookup for modules that ambient module
	// declarations (`declare module "fs" { ... }`) declare: a non-relative
	// specifier it answers is that module, ahead of the resolvers.
	SetAmbientModules(lookup func(specifier string) map[string]types.Type)

	// SetParseOptions configures the parsers the loader creates and whether
	// a module with syntax errors is still type-checked (see LoaderConfig).
	SetParseOptions(configure func(*parser.Parser), checkAfterParseErrors bool)
}

// ModuleRegistry manages the cache of loaded modules
type ModuleRegistry interface {
	// Get retrieves a module record by cache key (see ModuleCacheKey), or by
	// resolved path when the key misses.
	Get(specifier string) *ModuleRecord

	// GetByResolvedPath retrieves a module record by canonical resolved path.
	// Specifier aliases (fs vs node:fs, ./foo vs ./foo.ts) share one record.
	GetByResolvedPath(resolvedPath string) *ModuleRecord

	// Set stores a module record under a cache key (see ModuleCacheKey)
	Set(specifier string, record *ModuleRecord)

	// SetParsed updates a module record with parse results
	SetParsed(specifier string, result *ParseResult)

	// Remove removes a module from the cache
	Remove(specifier string)

	// RemoveFailed removes the modules that failed to load
	RemoveFailed()

	// Clear clears all cached modules
	Clear()

	// List returns all cached module specifiers
	List() []string

	// Size returns the number of cached modules
	Size() int

	// GetStats returns registry statistics
	GetStats() RegistryStats
}

// ParseWorkerPool manages parallel parsing of modules
type ParseWorkerPool interface {
	// Start initializes the worker pool
	Start(ctx context.Context, numWorkers int) error

	// Submit submits a parse job to the worker pool
	Submit(job *ParseJob) error

	// Results returns a channel of parse results
	Results() <-chan *ParseResult

	// Errors returns a channel of parse errors
	Errors() <-chan error

	// Shutdown gracefully shuts down the worker pool
	Shutdown(ctx context.Context) error

	// HasActiveJobs returns true if there are jobs in progress
	HasActiveJobs() bool

	// GetStats returns worker pool statistics
	GetStats() WorkerPoolStats
}

// TypeChecker interface for type checking modules
type TypeChecker interface {
	EnableModuleMode(modulePath string, loader ModuleLoader)
	Check(program *parser.Program) []errors.PaseratiError
	IsModuleMode() bool
	GetModuleExports() map[string]types.Type
}

// TypeOnlyExportsProvider is a TypeChecker that says which of a module's
// exports are type-only (ModuleRecord.TypeOnlyExports).
type TypeOnlyExportsProvider interface {
	TypeOnlyExports() map[string]string
}

// Compiler interface for compiling modules
type Compiler interface {
	EnableModuleMode(modulePath string, loader ModuleLoader)
	SetChecker(checker TypeChecker)
	SetSkipTypeCheck(skip bool)
	Compile(node parser.Node) (interface{}, []errors.PaseratiError)
	GetExportGlobalIndices() map[string]int
	GetReExports() map[string]vm.ModuleReExport
	// GetAllGlobalNames returns every name->heap-index mapping registered so
	// far in the shared heap allocator all module compilers coordinate
	// through - not just this compiler's own exports. See #107: the module
	// loader re-syncs this into the VM's heap after each module it compiles,
	// so name-existence checks keyed on the VM's copy stay current as
	// dependency modules are lazily compiled, instead of reflecting only
	// whatever existed when the entry module finished compiling.
	GetAllGlobalNames() map[string]int
}

// DependencyAnalyzer tracks module dependencies during loading
type DependencyAnalyzer interface {
	// MarkDiscovered marks a module as discovered
	MarkDiscovered(modulePath string)

	// IsDiscovered returns true if a module has been discovered
	IsDiscovered(modulePath string) bool

	// Parse tracking
	MarkParsing(modulePath string)
	MarkParsed(modulePath string, result *ParseResult)
	IsParsing(modulePath string) bool
	GetParseResult(modulePath string) *ParseResult

	// GetDependencyDepth returns how deep a module is in the dependency tree
	GetDependencyDepth(modulePath string) int

	// GetImportCount returns how many times a module is imported
	GetImportCount(modulePath string) int

	// AddDependency adds a dependency relationship
	AddDependency(from, to string)

	// GetDependencies returns all dependencies of a module
	GetDependencies(modulePath string) []string

	// GetTopologicalOrder returns modules in dependency-order for type checking
	GetTopologicalOrder() ([]string, error)

	// Statistics
	GetStats() DependencyStats

	// Clear resets the analyzer state
	Clear()
}
