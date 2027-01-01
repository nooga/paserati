package vm

import (
	"fmt"
	"unsafe"
)

// Import phases carried in OpDynamicImport's flags byte.
const (
	ImportPhaseEvaluation byte = 0 // import(...)
	ImportPhaseSource     byte = 1 // import.source(...)
	ImportPhaseDefer      byte = 2 // import.defer(...)

	// DynamicImportHasOptions marks an import() call with a second argument.
	DynamicImportHasOptions byte = 1 << 2
	dynamicImportPhaseMask  byte = 3
)

// supportedImportAttributes are the import attribute keys this host
// understands (HostGetSupportedImportAttributes).
var supportedImportAttributes = map[string]bool{"type": true}

// dynamicImport implements EvaluateImportCall from the point the specifier
// and options have been evaluated: it returns the promise for the module
// namespace, rejecting it on any abrupt completion. modulePath is the module
// the import() call appears in, which relative specifiers resolve against.
func (vm *VM) dynamicImport(specifierValue, options Value, flags byte, modulePath string) Value {
	return vm.importModule(specifierValue, options, flags, modulePath, vm.importsInJobs)
}

// EvaluateImportsInJobs chooses when import() runs a module that has not run
// yet. The standard has it do so in a job, after the code that called it; that
// is what on asks for. By default the module runs before import() returns, up
// to its first wait, and hosts have come to read the promise at once to
// implement a synchronous require() of a module. Such a host needs ImportNow
// instead when it turns this on.
func (vm *VM) EvaluateImportsInJobs(on bool) { vm.importsInJobs = on }

// ImportNow is import(specifier) in the module with the path referrer, or in
// none if that is "", except that the module always runs before it returns, up
// to its first wait. The promise it returns is thus pending only if the module
// or one it imports awaits something.
func (vm *VM) ImportNow(specifier, referrer string) Value {
	return vm.importModule(NewString(specifier), Undefined, ImportPhaseEvaluation, referrer, false)
}

func (vm *VM) importModule(specifierValue, options Value, flags byte, modulePath string, inJob bool) Value {
	baseObj := NewObject(vm.PromisePrototype).AsPlainObject()
	promiseObj := &PromiseObject{
		Object:           baseObj.Object,
		State:            PromisePending,
		Result:           Undefined,
		FulfillReactions: []PromiseReaction{},
		RejectReactions:  []PromiseReaction{},
	}
	promiseVal := Value{typ: TypePromise, obj: unsafe.Pointer(promiseObj)}
	reject := func(reason Value) Value {
		vm.rejectPromise(promiseObj, reason)
		return promiseVal
	}
	rejectWith := func(err error) Value {
		if ee, ok := err.(ExceptionError); ok {
			return reject(ee.GetExceptionValue())
		}
		return reject(NewString(err.Error()))
	}

	// ToString(specifier), rejecting instead of throwing.
	var specifier string
	if specifierValue.IsObject() || specifierValue.IsCallable() {
		var toStringMethod Value
		if ok, _, _ := vm.opGetProp(nil, 0, &specifierValue, "toString", &toStringMethod); ok && toStringMethod.IsCallable() {
			result, exc, threw := vm.callCatchingException(func() (Value, error) {
				return vm.Call(toStringMethod, specifierValue, nil)
			})
			if threw {
				return reject(exc)
			}
			specifier = result.ToString()
		} else {
			specifier = specifierValue.ToString()
		}
	} else {
		specifier = specifierValue.ToString()
	}

	// Import attributes from the options argument.
	var attributes map[string]string
	if flags&DynamicImportHasOptions != 0 && options != Undefined {
		if !options.IsObject() && !options.IsCallable() {
			return rejectWith(vm.NewTypeError("The second argument of import() must be an object"))
		}
		attributesObj, exc, threw := vm.callCatchingException(func() (Value, error) {
			return vm.GetProperty(options, "with")
		})
		if threw {
			return reject(exc)
		}
		if attributesObj != Undefined {
			if !attributesObj.IsObject() && !attributesObj.IsCallable() {
				return rejectWith(vm.NewTypeError("The 'with' option of import() must be an object"))
			}
			entries, exc, threw := vm.callCatchingException(func() (Value, error) {
				objectCtor, _ := vm.GetGlobal("Object")
				entriesFn, err := vm.GetProperty(objectCtor, "entries")
				if err != nil {
					return Undefined, err
				}
				return vm.Call(entriesFn, objectCtor, []Value{attributesObj})
			})
			if threw {
				return reject(exc)
			}
			if entries.IsArray() {
				list := entries.AsArray()
				var unsupported string
				for i := 0; i < list.Length(); i++ {
					entry := list.Get(i)
					if !entry.IsArray() || entry.AsArray().Length() < 2 {
						continue
					}
					key, value := entry.AsArray().Get(0), entry.AsArray().Get(1)
					if !value.IsString() {
						return rejectWith(vm.NewTypeError(fmt.Sprintf("Import attribute '%s' must be a string", key.ToString())))
					}
					if !supportedImportAttributes[key.ToString()] && unsupported == "" {
						unsupported = key.ToString()
					}
					if attributes == nil {
						attributes = map[string]string{}
					}
					attributes[key.ToString()] = value.ToString()
				}
				if loader, ok := vm.moduleLoader.(ImportLoader); ok && loader.ValidatesAttributes() {
					unsupported = ""
				}
				if unsupported != "" {
					return rejectWith(vm.NewSyntaxError(fmt.Sprintf("Unsupported import attribute '%s'", unsupported)))
				}
			}
		}
	}

	// Load and link now; a relative specifier resolves against the module
	// containing this import() call, which is not necessarily the one
	// running now.
	prevImportFrom := vm.currentModulePath
	if modulePath != "" {
		vm.currentModulePath = modulePath
	}
	defer func() { vm.currentModulePath = prevImportFrom }()

	phase := flags & dynamicImportPhaseMask
	ctx, contextKey, failure := vm.importedModule(specifier, attributes)
	if failure != nil {
		return reject(vm.moduleFailureReason(failure, specifier))
	}
	switch phase {
	case ImportPhaseSource:
		// GetModuleSource of a Source Text Module Record is always abrupt.
		return rejectWith(vm.NewSyntaxError(fmt.Sprintf("Source phase import is not available for module '%s'", specifier)))
	case ImportPhaseDefer:
		vm.resolvePromise(promiseObj, vm.createDeferredNamespace(contextKey))
		return promiseVal
	}
	evaluate := func() {
		vm.whenEvaluated(ctx, func(failure *moduleFailure) {
			if failure != nil {
				reject(vm.moduleFailureReason(failure, specifier))
				return
			}
			// The module's one cached [[Namespace]] (GetModuleNamespace).
			vm.resolvePromise(promiseObj, vm.createModuleNamespace(contextKey))
		})
	}
	if inJob {
		vm.scheduleInRealm(evaluate) // ContinueDynamicImport
	} else {
		evaluate()
	}
	return promiseVal
}

// callCatchingException runs op, which may call into JavaScript, and turns a
// thrown exception into a returned value, leaving the VM as it was before
// the call (no unwinding in progress).
func (vm *VM) callCatchingException(op func() (Value, error)) (Value, Value, bool) {
	savedFrameCount := vm.frameCount
	savedRegMark := vm.regDir.mark()
	savedUnwinding := vm.unwinding
	savedCurrentException := vm.currentException
	savedHasException := vm.hasException

	result, err := op()
	if err == nil && !vm.unwinding {
		return result, Undefined, false
	}
	var exceptionVal Value
	if vm.hasException {
		exceptionVal = vm.currentException
	} else if ee, ok := err.(ExceptionError); ok {
		exceptionVal = ee.GetExceptionValue()
	} else if err != nil {
		exceptionVal = NewString(err.Error())
	}
	vm.dropFramesTo(savedFrameCount)
	vm.regDir.popTo(savedRegMark)
	vm.unwinding = savedUnwinding
	vm.currentException = savedCurrentException
	vm.hasException = savedHasException
	return Undefined, exceptionVal, true
}
