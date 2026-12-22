package modules

import (
	stderrors "errors"
	"fmt"
	"sort"
	"strings"

	"github.com/nooga/paserati/pkg/parser"
	"github.com/nooga/paserati/pkg/vm"
)

// ImportRequest is a request for a module: what is imported, by which
// module, with which attributes, and whether by import().
type ImportRequest = vm.ImportRequest

// ImportError is an error from a resolver that is a JavaScript exception.
// Unlike any other error it ends the resolution (no further resolver is
// asked), and the program gets the exception itself: import() rejects with
// it, and a static import throws it before any module of the graph is
// evaluated. It is not remembered: the next import() asks the resolver again.
type ImportError = vm.ImportError

// RequestResolver is a ModuleResolver that is told everything about a
// request. The loader calls ResolveImport instead of Resolve. Like Resolve,
// it is asked once for each combination of specifier, importer and
// attributes, as long as it succeeds.
//
// The loader keeps modules apart by ResolvedPath, so a resolver that answers
// the same file differently depending on the attributes must give the answers
// different paths. JSON modules (`with { type: "json" }`) are the exception:
// the loader keeps those apart itself.
//
// With a RequestResolver in the chain, attributes are the host's to check:
// import() accepts any, where it otherwise supports only "type".
type RequestResolver interface {
	ModuleResolver
	ResolveImport(req ImportRequest) (*ResolvedModule, error)
}

// attributesKey identifies a set of attributes; it is empty for none.
func attributesKey(attributes map[string]string) string {
	if len(attributes) == 0 {
		return ""
	}
	parts := make([]string, 0, len(attributes))
	for k, v := range attributes {
		parts = append(parts, fmt.Sprintf("\x00%q:%q", k, v))
	}
	sort.Strings(parts)
	return strings.Join(parts, "")
}

// requestKey is the key a request's module is cached under.
func requestKey(req ImportRequest) string {
	return ModuleCacheKey(req.Specifier, req.Referrer) + attributesKey(req.Attributes)
}

// jsonModulePath is the path a JSON module goes by. The same file can also be
// imported as code unless its name says otherwise.
func jsonModulePath(resolvedPath string) string {
	if strings.HasSuffix(resolvedPath, ".json") {
		return resolvedPath
	}
	return resolvedPath + "\x00json"
}

// LoadImport loads the module req asks for.
func (ml *moduleLoader) LoadImport(req ImportRequest) (vm.ModuleRecord, error) {
	if req.Dynamic {
		ml.RetryFailed()
		if len(req.Attributes) > 0 && !ml.usesAttributes(req.Specifier) {
			req.Attributes = nil
		}
	}
	return ml.loadRequest(req, true)
}

// usesAttributes reports whether the attributes of an import() of specifier
// mean anything to the resolver that answers it. A resolver that is not told
// about them has always had its answer taken as it is: it may be a program
// made from the JSON file that `with { type: "json" }` names.
func (ml *moduleLoader) usesAttributes(specifier string) bool {
	for _, r := range ml.resolvers {
		if !r.CanResolve(specifier) {
			continue
		}
		switch r.(type) {
		case RequestResolver, *FileSystemResolver:
			return true
		}
		return false
	}
	return true
}

// ValidatesAttributes reports whether a RequestResolver checks attributes.
func (ml *moduleLoader) ValidatesAttributes() bool {
	for _, r := range ml.resolvers {
		if _, ok := r.(RequestResolver); ok {
			return true
		}
	}
	return false
}

// RetryFailed forgets the modules that failed to load, so that they are
// loaded again when next requested. It does nothing while a load is in
// progress, whose modules must all see the same failures.
func (ml *moduleLoader) RetryFailed() {
	if ml.loadDepth > 0 || ml.declaring > 0 {
		return
	}
	ml.mutex.Lock()
	ml.refused = nil
	ml.mutex.Unlock()
	if ml.failed {
		ml.failed = false
		ml.registry.RemoveFailed()
	}
}

// NoteImports records the attributes program, the module at path, imports
// its modules with. LoadModule and GetModule are given no attributes and use
// these: if one specifier is imported with several, those of its first
// import.
func (ml *moduleLoader) NoteImports(program *parser.Program, path string) {
	ml.noteImports(extractImportSpecs(program), path)
}

func (ml *moduleLoader) noteImports(specs []*ImportSpec, path string) {
	var first map[string]bool
	for _, spec := range specs {
		key := ModuleCacheKey(spec.ModulePath, path)
		if first[key] {
			continue
		}
		if first == nil {
			first = map[string]bool{}
		}
		first[key] = true
		if len(spec.Attributes) > 0 {
			if ml.attributes == nil {
				ml.attributes = map[string]map[string]string{}
			}
			ml.attributes[key] = spec.Attributes
		} else {
			delete(ml.attributes, key)
		}
	}
}

// requestFor is the request behind a lookup that names no attributes.
func (ml *moduleLoader) requestFor(specifier, fromPath string) ImportRequest {
	return ImportRequest{Specifier: specifier, Referrer: fromPath, Attributes: ml.attributes[ModuleCacheKey(specifier, fromPath)]}
}

// resolveRequest finds the module req asks for through the resolver chain.
func (ml *moduleLoader) resolveRequest(req ImportRequest) (*ResolvedModule, error) {
	key := requestKey(req)
	ml.mutex.RLock()
	err := ml.refused[key]
	ml.mutex.RUnlock()
	if err != nil {
		return nil, err
	}
	for _, resolver := range ml.resolvers {
		if !resolver.CanResolve(req.Specifier) {
			continue
		}
		debugPrintf("// [ModuleLoader] Trying resolver: %T\n", resolver)
		resolved, err := ml.callResolver(resolver, req)
		if err == nil {
			debugPrintf("// [ModuleLoader] Resolved to: %s\n", resolved.ResolvedPath)
			return resolved, nil
		}
		debugPrintf("// [ModuleLoader] Resolver failed: %v\n", err)
		var thrown *ImportError
		if stderrors.As(err, &thrown) {
			// Everything that needs this module in the load going on gets
			// the same exception.
			ml.mutex.Lock()
			if ml.refused == nil {
				ml.refused = map[string]error{}
			}
			ml.refused[key] = err
			ml.mutex.Unlock()
			return nil, err
		}
		// Continue to next resolver if this one fails
	}
	return nil, fmt.Errorf("no resolver could handle specifier: %s", req.Specifier)
}

// callResolver asks resolver for req, one call at a time unless the resolver
// allows more.
func (ml *moduleLoader) callResolver(resolver ModuleResolver, req ImportRequest) (*ResolvedModule, error) {
	if cr, ok := resolver.(ConcurrentResolver); !ok || !cr.ConcurrentSafe() {
		ml.resolveMu.Lock()
		defer ml.resolveMu.Unlock()
	}
	if rr, ok := resolver.(RequestResolver); ok {
		return rr.ResolveImport(req)
	}
	return resolver.Resolve(req.Specifier, req.Referrer)
}
