package vm

import "unsafe"

// Helpers the ShadowRealm built-in (pkg/builtins/shadowrealm_init.go) needs
// from the VM: catching a JS exception thrown by a call, importing a module
// into whichever realm is current, and creating a promise in that realm.

// CallCatchingException runs op and reports whether it threw. When it did,
// the thrown value comes back as the second result and the VM's frame,
// register and exception state are restored to what they were before op, so
// the caller can replace the exception with one of its own (as the ShadowRealm
// boundary does, turning every abrupt completion into a TypeError).
func (vm *VM) CallCatchingException(op func() (Value, error)) (Value, Value, bool) {
	return vm.callCatchingException(op)
}

// CallerModulePath is the module path of the innermost bytecode frame, the
// base a relative specifier resolves against when a native function such as
// ShadowRealm.prototype.importValue imports on behalf of its caller.
func (vm *VM) CallerModulePath() string {
	for i := vm.frameCount - 1; i >= 0; i-- {
		fr := &vm.frames[i]
		if fr.closure != nil && fr.closure.Fn != nil && fr.closure.Fn.Chunk != nil {
			if p := fr.closure.Fn.Chunk.ModulePath; p != "" {
				return p
			}
		}
	}
	return ""
}

// ImportModule is import(specifier) evaluated in the current realm: it loads,
// links and evaluates the module and returns a promise (from the current
// realm) for its namespace. modulePath is the module relative specifiers
// resolve against.
func (vm *VM) ImportModule(specifier string, modulePath string) Value {
	return vm.dynamicImport(NewString(specifier), Undefined, ImportPhaseEvaluation, modulePath)
}

// NewPromiseInCurrentRealm creates a pending promise whose [[Prototype]] is
// the current realm's %Promise.prototype%, returning both the value and the
// record to settle with ResolvePromise / RejectPromise.
func (vm *VM) NewPromiseInCurrentRealm() (Value, *PromiseObject) {
	baseObj := NewObject(vm.PromisePrototype).AsPlainObject()
	promiseObj := &PromiseObject{
		Object:           baseObj.Object,
		State:            PromisePending,
		Result:           Undefined,
		FulfillReactions: []PromiseReaction{},
		RejectReactions:  []PromiseReaction{},
		prototype:        vm.PromisePrototype,
	}
	return Value{typ: TypePromise, obj: unsafe.Pointer(promiseObj)}, promiseObj
}
