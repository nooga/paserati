package vm

import (
	"errors"
	"fmt"
)

// What an identifier inside a `with` block does to the objects of the block:
// the object environment record of ECMA-262 9.1.1.2. All of it can run user
// code (a has trap, a getter, Symbol.unscopables), and all of that can throw.
// The functions here hand the exception on as a Go error, and the opcodes turn
// it into a throw in one place, settleHelper.

// errThrown stands for an exception that is already in flight: the helper that
// reports it has thrown it itself.
var errThrown = errors.New("exception in flight")

// thrownBy is err, or errThrown if a helper threw without returning an error.
func (vm *VM) thrownBy(err error) error {
	if vm.unwinding || vm.handlerFound {
		return errThrown
	}
	return err
}

// hasPropertyNamed is obj.[[HasProperty]](name).
func (vm *VM) hasPropertyNamed(obj Value, name string) (bool, error) {
	for {
		if obj.Type() == TypeObject {
			po := obj.AsPlainObject()
			proxy := plainChainProxyFor(po, keyFromString(name))
			if proxy.Type() != TypeProxy {
				return po.Has(name), nil
			}
			obj = proxy
		}
		if obj.Type() != TypeProxy {
			return vm.proxyHasPropertyFallback(obj, name), nil
		}
		trap, target, err := vm.proxyTrap(obj.AsProxy(), "has")
		if err != nil {
			return false, err
		}
		if trap.Type() != TypeUndefined {
			result, err := vm.Call(trap, obj.AsProxy().handler, []Value{target, NewString(name)})
			return result.IsTruthy(), vm.thrownBy(err)
		}
		obj = target
	}
}

// proxyTrap is the trap called name of proxy, Undefined if it has none, and
// the proxy's target.
func (vm *VM) proxyTrap(proxy *ProxyObject, name string) (trap, target Value, err error) {
	if proxy.Revoked {
		return Undefined, Undefined, vm.NewTypeError("Cannot perform '" + name + "' on a proxy that has been revoked")
	}
	trap, ok := proxyGetTrap(proxy.handler, name)
	if !ok || trap.Type() == TypeUndefined || trap.Type() == TypeNull {
		return Undefined, proxy.target, nil
	}
	if !trap.IsCallable() {
		return Undefined, Undefined, vm.NewTypeError("'" + name + "' on proxy: trap is not a function")
	}
	return trap, proxy.target, nil
}

// deletePropertyNamed is obj.[[Delete]](name).
func (vm *VM) deletePropertyNamed(obj Value, name string) (bool, error) {
	for obj.Type() == TypeProxy {
		trap, target, err := vm.proxyTrap(obj.AsProxy(), "deleteProperty")
		if err != nil {
			return false, err
		}
		if trap.Type() != TypeUndefined {
			result, err := vm.Call(trap, obj.AsProxy().handler, []Value{target, NewString(name)})
			return result.IsTruthy(), vm.thrownBy(err)
		}
		obj = target
	}
	switch kind := obj.Type(); {
	case kind == TypeObject:
		po := obj.AsPlainObject()
		if po != vm.GlobalObject {
			return po.DeleteOwn(name), nil
		}
		if idx, ok := vm.heap.PropertySlot(name); ok && !vm.heap.IsConfigurable(idx) {
			return false, nil
		}
		deleted := po.DeleteOwn(name)
		if deleted {
			vm.GlobalPropertyDeleted(name)
		}
		return deleted, nil
	case kind == TypeDictObject:
		return obj.AsDictObject().DeleteOwn(name), nil
	case kind == TypeArray:
		if idx, ok := tryParseArrayIndex(name); ok {
			return obj.AsArray().DeleteIndex(idx), nil
		}
		return name != "length" && obj.AsArray().DeleteOwn(name), nil
	case kind == TypeArguments:
		return obj.AsArguments().argumentsDelete(name), nil
	case isPlainSideTableKind(kind) || kind == TypeTypedArray:
		return deleteSideTableProp(obj, keyFromString(name)), nil
	}
	return false, nil
}

// withHasBinding is HasBinding of the object environment record of obj.
func (vm *VM) withHasBinding(obj Value, name string) (bool, error) {
	has, err := vm.hasPropertyNamed(obj, name)
	if err != nil || !has {
		return false, err
	}
	unscopables, err := vm.getSymbolPropertyWithReceiver(obj, vm.SymbolUnscopables, obj)
	if err = vm.thrownBy(err); err != nil {
		return false, err
	}
	if !unscopables.IsObject() && !unscopables.IsCallable() {
		return true, nil
	}
	blocked, err := vm.GetProperty(unscopables, name)
	return !blocked.IsTruthy(), vm.thrownBy(err)
}

// withBinding finds the with object that binds name for the current frame, a
// call of closure: its own, innermost first, then those the closure captured.
// It is Undefined if none does.
func (vm *VM) withBinding(closure *ClosureObject, name string) (Value, error) {
	sources := [2][]Value{vm.frameWithObjects()}
	if closure != nil {
		sources[1] = closure.WithObjects
	}
	for _, objects := range sources {
		for i := len(objects) - 1; i >= 0; i-- {
			if bound, err := vm.withHasBinding(objects[i], name); err != nil || bound {
				return objects[i], err
			}
		}
	}
	return Undefined, nil
}

// withBindingValue is GetBindingValue of the object environment record of obj.
// The binding can be gone: the unscopables getter, or whatever ran since the
// name was resolved, may have deleted it.
func (vm *VM) withBindingValue(obj Value, name string, strict bool) (Value, error) {
	has, err := vm.hasPropertyNamed(obj, name)
	if err != nil {
		return Undefined, err
	}
	if !has {
		if strict {
			return Undefined, vm.NewReferenceError(fmt.Sprintf("%s is not defined", name))
		}
		return Undefined, nil
	}
	value, err := vm.GetProperty(obj, name)
	return value, vm.thrownBy(err)
}

// resolveWith is withBinding for an opcode.
//
//go:noinline
func (vm *VM) resolveWith(frame *CallFrame, ip int, name string) (Value, storeOutcome) {
	frame.ip = ip
	vm.helperCallDepth++
	obj, err := vm.withBinding(frame.closure, name)
	vm.helperCallDepth--
	return obj, vm.settleHelper(err)
}

// getWithBinding reads name from obj, which resolveWith found.
//
//go:noinline
func (vm *VM) getWithBinding(frame *CallFrame, ip int, obj Value, name string) (Value, storeOutcome) {
	frame.ip = ip
	vm.helperCallDepth++
	value, err := vm.withBindingValue(obj, name, frame.closure.Fn.Chunk.IsStrict)
	vm.helperCallDepth--
	return value, vm.settleHelper(err)
}

// getWith reads name from the with object that binds it, if one does.
//
//go:noinline
func (vm *VM) getWith(frame *CallFrame, ip int, name string) (value Value, found bool, outcome storeOutcome) {
	obj, outcome := vm.resolveWith(frame, ip, name)
	if outcome != storeContinue || obj.Type() == TypeUndefined {
		return Undefined, false, outcome
	}
	value, outcome = vm.getWithBinding(frame, ip, obj, name)
	return value, true, outcome
}

// setWithBinding assigns to name in obj, which resolveWith found: it is
// SetMutableBinding of the object environment record of obj.
//
//go:noinline
func (vm *VM) setWithBinding(frame *CallFrame, ip int, obj Value, name string, value Value) storeOutcome {
	frame.ip = ip
	vm.helperCallDepth++
	has, err := vm.hasPropertyNamed(obj, name)
	vm.helperCallDepth--
	if err == nil && !has && frame.closure.Fn.Chunk.IsStrict {
		err = vm.NewReferenceError(fmt.Sprintf("Cannot assign to deleted binding '%s' in strict mode", name))
	}
	if outcome := vm.settleHelper(err); outcome != storeContinue {
		return outcome
	}
	if ok, _, _ := vm.opSetProp(ip, &obj, name, &value); !ok {
		return vm.afterThrow()
	}
	return storeContinue
}

// deleteWith deletes name from the with object that binds it, if one does.
//
//go:noinline
func (vm *VM) deleteWith(frame *CallFrame, ip int, name string) (deleted, found bool, outcome storeOutcome) {
	obj, outcome := vm.resolveWith(frame, ip, name)
	if outcome != storeContinue || obj.Type() == TypeUndefined {
		return false, false, outcome
	}
	vm.helperCallDepth++
	deleted, err := vm.deletePropertyNamed(obj, name)
	vm.helperCallDepth--
	return deleted, true, vm.settleHelper(err)
}

// storeGlobalNamed assigns to the global called name for code in a with block,
// whose objects do not have it, as OpSetGlobal assigns to one by its slot.
//
//go:noinline
func (vm *VM) storeGlobalNamed(frame *CallFrame, ip int, name string, value Value) storeOutcome {
	frame.ip = ip
	chunk := frame.closure.Fn.Chunk
	if idx, ok := vm.heap.nameToIndex[name]; ok {
		current, set := vm.heap.Get(idx)
		switch {
		case set && current.typ == TypeUninitialized:
			vm.ThrowReferenceError(uninitializedBinding(name))
			return vm.afterThrow()
		case !vm.heap.IsWritable(idx):
			if !chunk.IsStrict {
				return storeContinue
			}
			vm.ThrowTypeError(fmt.Sprintf("Cannot assign to read only property '%s'", name))
			return vm.afterThrow()
		case set:
			vm.setGlobalInTable(uint16(idx), value)
			return storeContinue
		}
		return vm.storeUnboundGlobal(frame, ip, idx, value, chunk)
	}
	global := NewValueFromPlainObject(vm.GlobalObject)
	if chunk.IsStrict {
		vm.helperCallDepth++
		has, err := vm.hasPropertyNamed(global, name)
		vm.helperCallDepth--
		if err == nil && !has {
			err = vm.NewReferenceError(fmt.Sprintf("%s is not defined", name))
		}
		if outcome := vm.settleHelper(err); outcome != storeContinue {
			return outcome
		}
	}
	if ok, _, _ := vm.opSetProp(ip, &global, name, &value); !ok {
		return vm.afterThrow()
	}
	return storeContinue
}
