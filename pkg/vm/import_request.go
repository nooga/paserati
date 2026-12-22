package vm

import (
	stderrors "errors"

	"github.com/nooga/paserati/pkg/errors"
)

// ImportRequest is a request for a module (HostLoadImportedModule's
// referrer and moduleRequest).
type ImportRequest struct {
	Specifier string
	// Referrer is the resolved path of the importing module.
	Referrer string
	// Attributes are the import attributes (`with { type: "json" }`); nil if
	// there are none.
	Attributes map[string]string
	// Dynamic is true for import(), false for import and export
	// declarations.
	Dynamic bool
}

// ImportLoader is a ModuleLoader that tells requests for one specifier apart
// by their attributes.
type ImportLoader interface {
	ModuleLoader
	// LoadImport loads the module req asks for. A module whose load failed
	// before is tried again if req is dynamic.
	LoadImport(req ImportRequest) (ModuleRecord, error)
	// ValidatesAttributes reports whether the host decides which attributes
	// it supports. Otherwise "type" is the only one.
	ValidatesAttributes() bool
}

// ImportError is a failure to load a module that is a JavaScript exception.
// It reaches the program as Thrown itself: import() rejects with it, and a
// static import throws it before any module of the graph is evaluated.
type ImportError struct {
	Thrown Value
}

func (e *ImportError) Error() string {
	if e.Thrown.Type() == TypeObject {
		if msg, ok := e.Thrown.AsPlainObject().GetOwn("message"); ok && msg.IsString() {
			return msg.ToString()
		}
	}
	return e.Thrown.Inspect()
}

// ImportErrorValue returns the exception behind err if loading a module
// failed with one, however deep in the graph.
func ImportErrorValue(err error) (Value, bool) {
	var ie *ImportError
	if stderrors.As(err, &ie) {
		return ie.Thrown, true
	}
	return Undefined, false
}

// UncaughtError is the error a run that ends with the uncaught exception exc
// is reported with.
func (vm *VM) UncaughtError(exc Value) *errors.RuntimeError {
	return &errors.RuntimeError{
		Position: errors.Position{Line: 1, Column: 1},
		Msg:      "Uncaught exception: " + vm.formatExceptionDisplay(exc),
		Thrown:   exc,
	}
}

// importedModule returns the module an import() of specifier in the current
// module asks for, instantiated but not evaluated, and its key in
// moduleContexts.
func (vm *VM) importedModule(specifier string, attributes map[string]string) (*ModuleContext, string, *moduleFailure) {
	loader, ok := vm.moduleLoader.(ImportLoader)
	if known := vm.moduleContexts[specifier]; !ok || (known != nil && len(attributes) == 0) {
		ctx, status := vm.moduleContextFor(specifier)
		if status != InterpretOK {
			return nil, "", vm.takeModuleFailure()
		}
		key, _ := vm.moduleContextKey(specifier)
		return ctx, key, nil
	}
	rec, err := loader.LoadImport(ImportRequest{
		Specifier:  specifier,
		Referrer:   vm.moduleFromPath(),
		Attributes: attributes,
		Dynamic:    true,
	})
	if err != nil || rec == nil {
		vm.moduleLoadError(specifier, err)
		return nil, "", vm.takeModuleFailure()
	}
	key := rec.GetResolvedPath()
	if key == "" {
		key = specifier
	}
	ctx, status := vm.moduleContextOf(specifier, key, rec)
	if status != InterpretOK {
		return nil, "", vm.takeModuleFailure()
	}
	return ctx, key, nil
}

// moduleLoadError records that the loader has no module for specifier.
func (vm *VM) moduleLoadError(specifier string, err error) InterpretResult {
	if err == nil {
		err = stderrors.New("module loader returned no record")
	}
	return vm.runtimeErrorFrom(err, "Failed to load module '%s': %s", specifier, err.Error())
}
