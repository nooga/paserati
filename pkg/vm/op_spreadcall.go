package vm

// endSpreadCall is what f(...args) and o.m(...args) do once prepareCall is
// back: throw the callee's error, if it returned one, and see whether anything
// was thrown. It reports whether to go on at the ip of the top frame, which is
// that of a handler if one was found. If not, the exception is for the native
// code that called run.
func (vm *VM) endSpreadCall(err error, wasUnwinding bool) bool {
	if vm.handlerFound {
		// The exception has been caught already, and err, if any, is about it.
		vm.handlerFound = false
		vm.escapedDirectCallBoundary = false
		return true
	}
	if err != nil {
		vm.throwException(vm.errorValue(err))
	}
	vm.handlerFound = false
	vm.escapedDirectCallBoundary = false
	if vm.frameCount == 0 {
		return false
	}
	thrown := err != nil || (vm.unwinding && !wasUnwinding)
	return !thrown || !vm.unwindingCrossedNative
}

// errorValue is the JavaScript value to throw for an error that a native
// function returned.
func (vm *VM) errorValue(err error) Value {
	if ee, ok := err.(ExceptionError); ok {
		return ee.GetExceptionValue()
	}
	if ctor, ok := vm.GetGlobal("Error"); ok {
		if v, callErr := vm.Call(ctor, Undefined, []Value{NewString(err.Error())}); callErr == nil {
			return v
		}
	}
	obj := NewObject(vm.ErrorPrototype).AsPlainObject()
	obj.SetOwnNonEnumerable("name", NewString("Error"))
	obj.SetOwnNonEnumerable("message", NewString(err.Error()))
	return NewValueFromPlainObject(obj)
}
