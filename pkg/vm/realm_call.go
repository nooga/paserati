package vm

// Calls between realms.
//
// A function runs in the realm it was created in ([[Realm]], ECMA-262 10.2.1.1
// PrepareForOrdinaryCall), whichever realm its caller is in: its globals, its
// module's top-level bindings, the prototypes of the objects its literals make
// and the errors it raises all come from there. The VM keeps the current
// realm's heap, global object and intrinsics in its own fields, so a call that
// leaves the current realm has to switch them and switch back when the callee
// returns or throws.
//
// Such a call is made like a native function's call back into JavaScript: a
// nested run loop under WithRealm. Its result and its exceptions then take the
// paths every call site already has for native callees, and the run loop itself
// never has to know which realm a frame belongs to. Calls that stay in one
// realm, nearly all of them, pay one comparison.

// foreignRealm returns the realm fn has to run in when that is not the current
// one, else nil. Functions without a recorded realm run where they are called.
func (vm *VM) foreignRealm(fn *FunctionObject) *Realm {
	if fn.HomeRealm == vm.currentRealm {
		return nil
	}
	return fn.HomeRealm
}

// foreignRealmOf is foreignRealm for a function value.
func (vm *VM) foreignRealmOf(fn Value) *Realm {
	switch fn.Type() {
	case TypeClosure:
		return vm.foreignRealm(fn.AsClosure().Fn)
	case TypeFunction:
		return vm.foreignRealm(fn.AsFunction())
	}
	return nil
}

// callInRealm calls fn in realm. The result follows prepareCall's convention
// for a callee that ran to completion: the value is in callerRegisters, or err
// carries the exception.
//
//go:noinline
func (vm *VM) callInRealm(realm *Realm, fn, thisValue Value, args []Value, destReg byte, callerRegisters []Value) error {
	result, err := vm.inRealm(realm, func() (Value, error) {
		return vm.executeUserFunctionSafe(fn, thisValue, args)
	})
	if err != nil {
		return err
	}
	callerRegisters[destReg] = result
	return nil
}

// inRealm runs fn with realm current.
func (vm *VM) inRealm(realm *Realm, fn func() (Value, error)) (result Value, err error) {
	vm.WithRealm(realm, func() { result, err = fn() })
	return result, err
}

// constructCaller is where the innermost cross-realm construct call came from.
type constructCaller struct {
	realm *Realm
	// depth is the frame count once the constructor's own frame is gone.
	depth int
}

// constructInRealm is ConstructWithNewTarget for a constructor of realm, which
// is not the current one.
func (vm *VM) constructInRealm(realm *Realm, constructor Value, args []Value, newTarget Value) (Value, error) {
	prev := vm.constructCaller
	// The sentinel frame below the constructor's is still there on return.
	vm.constructCaller = constructCaller{realm: vm.currentRealm, depth: vm.frameCount + 1}
	defer func() { vm.constructCaller = prev }()
	return vm.inRealm(realm, func() (Value, error) {
		return vm.ConstructWithNewTarget(constructor, args, newTarget)
	})
}

// constructCallerRealm is the realm for the errors of [[Construct]] itself
// (ECMA-262 10.2.2): it checks what a derived constructor returned after
// leaving the constructor's execution context, hence in the caller's realm.
func (vm *VM) constructCallerRealm() *Realm {
	if c := vm.constructCaller; c.realm != nil && c.depth == vm.frameCount {
		return c.realm
	}
	return vm.currentRealm
}

// throwConstructTypeError is ThrowTypeError in constructCallerRealm.
func (vm *VM) throwConstructTypeError(message string) {
	if realm := vm.constructCallerRealm(); realm != vm.currentRealm {
		vm.throwConstructError(vm.newErrorHelperInRealm(realm, "TypeError", message))
		return
	}
	vm.ThrowTypeError(message)
}

// throwConstructReferenceError is ThrowReferenceError in constructCallerRealm.
func (vm *VM) throwConstructReferenceError(message string) {
	if realm := vm.constructCallerRealm(); realm != vm.currentRealm {
		vm.throwConstructError(vm.newErrorHelperInRealm(realm, "ReferenceError", message))
		return
	}
	vm.ThrowReferenceError(message)
}

// functionForClosure returns the function object for a closure over the
// compiled function fn that frame is creating, with its [[Realm]] set: the
// enclosing function's (the Function constructor of another realm gives its
// function that realm), else the current one. A chunk normally belongs to one
// realm, but one that InstantiateChunk could not copy runs in several (see
// SharedModuleChunkFallbacks); the closures of each then need their own copy.
func (vm *VM) functionForClosure(fn *FunctionObject, frame *CallFrame) *FunctionObject {
	realm := vm.currentRealm
	if frame.closure != nil && frame.closure.Fn != nil && frame.closure.Fn.HomeRealm != nil {
		realm = frame.closure.Fn.HomeRealm
	}
	return fn.inRealm(realm)
}

// inRealm returns fn as a function of realm: fn itself, unless it already
// belongs to another one.
func (fn *FunctionObject) inRealm(realm *Realm) *FunctionObject {
	if fn.HomeRealm == realm {
		return fn
	}
	if fn.HomeRealm == nil {
		fn.HomeRealm = realm
		return fn
	}
	c := *fn
	c.HomeRealm = realm
	c.Properties = nil
	c.cachedClosure = nil
	return &c
}

// constructAcrossRealm is `new constructor(...args)` (or super(...args), with
// the caller's new.target) for a constructor of another realm. handled is
// false when the constructor belongs to the current realm.
//
//go:noinline
func (vm *VM) constructAcrossRealm(constructor Value, args []Value, inheritNewTarget bool, frame *CallFrame, callerIP int) (result Value, handled bool, err error) {
	if vm.foreignRealmOf(constructor) == nil {
		return Undefined, false, nil
	}
	frame.ip = callerIP
	newTarget := constructor
	if inheritNewTarget && frame.isConstructorCall && frame.newTargetValue.Type() != TypeUndefined {
		newTarget = frame.newTargetValue
	}
	result, err = vm.ConstructWithNewTarget(constructor, append([]Value(nil), args...), newTarget)
	return result, true, err
}

// newAcrossRealm is OpNew for a constructor of another realm: the arguments
// follow the constructor in the caller's registers. It reports whether the
// instance was stored; if not, it has thrown.
//
//go:noinline
func (vm *VM) newAcrossRealm(constructor Value, constructorReg byte, argCount int, inheritNewTarget bool, frame *CallFrame, callerIP int, destReg byte, callerRegisters []Value) bool {
	args := make([]Value, argCount)
	for i := range args {
		args[i] = Undefined
	}
	if first := int(constructorReg) + 1; first < len(callerRegisters) {
		copy(args, callerRegisters[first:])
	}
	result, _, err := vm.constructAcrossRealm(constructor, args, inheritNewTarget, frame, callerIP)
	if err != nil {
		vm.throwConstructError(err)
		return false
	}
	callerRegisters[destReg] = result
	return true
}

// throwConstructError raises the error a nested construct call returned.
func (vm *VM) throwConstructError(err error) {
	if ee, ok := err.(ExceptionError); ok {
		vm.throwException(ee.GetExceptionValue())
	} else {
		vm.ThrowTypeError(err.Error())
	}
}
