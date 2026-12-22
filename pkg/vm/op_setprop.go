package vm

import (
	"fmt"
)

const debugOpSetProp = false

// throwFromCallError turns an error returned by vm.Call into an in-flight VM
// exception. An ExceptionError already carries a JS value, so it is re-thrown
// as-is; anything else is a Go-level failure and gets wrapped in a JS Error
// first. Callers should `return false, InterpretRuntimeError, Undefined`
// immediately after calling this.
//
// The same logic appears inline at ~11 other call sites across this package.
// This is deliberately NOT a refactor of those - it exists so the two
// primitive-base paths in opSetProp below, which previously had no error
// handling at all, can propagate without another 35-line copy each.
func (vm *VM) throwFromCallError(err error) {
	if ee, ok := err.(ExceptionError); ok {
		vm.throwException(ee.GetExceptionValue())
		return
	}
	var excVal Value
	if errCtor, ok := vm.GetGlobal("Error"); ok {
		if res, callErr := vm.Call(errCtor, Undefined, []Value{NewString(err.Error())}); callErr == nil {
			excVal = res
		}
	}
	if excVal.Type() == 0 {
		eo := NewObject(vm.ErrorPrototype).AsPlainObject()
		eo.SetOwn("name", NewString("Error"))
		eo.SetOwn("message", NewString(err.Error()))
		excVal = NewValueFromPlainObject(eo)
	}
	vm.throwException(excVal)
}

// setSideTableProp is ordinary [[Set]] of a string key on a value whose own
// properties live in its OwnPropertiesTable side table: an accessor on the
// [[Prototype]] chain wins, otherwise the write goes through setOwnChecked
// (writability, extensibility, own accessors). The Map/Set/Promise/RegExp
// cases below open-code the same sequence.
func (vm *VM) setSideTableProp(objVal *Value, propName string, valueToSet *Value) (bool, InterpretResult, Value) {
	if handled, ok, status, val := vm.checkCustomProtoChainAccessorSetter(vm.PrototypeOf(*objVal), propName, objVal, valueToSet); handled {
		return ok, status, val
	}
	props := EnsureOwnPropertiesTable(*objVal)
	if props == nil {
		return true, InterpretOK, *valueToSet
	}
	return vm.setOwnChecked(props, propName, *objVal, *valueToSet)
}

func (vm *VM) opSetProp(ip int, objVal *Value, propName string, valueToSet *Value) (bool, InterpretResult, Value) {
	if debugOpSetProp {
		fmt.Printf("[DEBUG opSetProp] ENTRY: propName=%q, objType=%s, valueType=%s\n", propName, objVal.TypeName(), valueToSet.TypeName())
	}

	// Handle Proxy objects first
	if objVal.Type() == TypeProxy {
		proxy := objVal.AsProxy()
		if proxy.Revoked {
			// Proxy is revoked, throw TypeError
			var excVal Value
			if typeErrCtor, ok := vm.GetGlobal("TypeError"); ok {
				if res, callErr := vm.Call(typeErrCtor, Undefined, []Value{NewString("Cannot set property on a revoked Proxy")}); callErr == nil {
					excVal = res
				}
			}
			if excVal.Type() == 0 {
				eo := NewObject(vm.ErrorPrototype).AsPlainObject()
				eo.SetOwn("name", NewString("TypeError"))
				eo.SetOwn("message", NewString("Cannot set property on a revoked Proxy"))
				excVal = NewValueFromPlainObject(eo)
			}
			vm.throwException(excVal)
			return false, InterpretRuntimeError, Undefined
		}

		// Check if handler has a set trap. GetMethod(handler, "set") per
		// spec: an inherited trap counts, not just an own one -
		// getInheritedGeneric (not getOwnGeneric) for the same reason
		// proxyGetTrap replaced a bare handler.AsPlainObject().GetOwn(...)
		// at the other trap call sites in this package; unlike proxyGetTrap,
		// getInheritedGeneric also covers the full range of handler kinds
		// getOwnGeneric already did (Array, Closure, Function, ...), not
		// just TypeObject/TypeDictObject.
		setTrap, ok := vm.getInheritedGeneric(proxy.handler, "set")
		if ok && setTrap.Type() != TypeUndefined && setTrap.Type() != TypeNull {
			// Validate trap is callable
			if !setTrap.IsCallable() {
				var excVal Value
				if typeErrCtor, ok := vm.GetGlobal("TypeError"); ok {
					if res, callErr := vm.Call(typeErrCtor, Undefined, []Value{NewString("'set' on proxy: trap is not a function")}); callErr == nil {
						excVal = res
					}
				}
				if excVal.Type() == 0 {
					eo := NewObject(vm.ErrorPrototype).AsPlainObject()
					eo.SetOwn("name", NewString("TypeError"))
					eo.SetOwn("message", NewString("'set' on proxy: trap is not a function"))
					excVal = NewValueFromPlainObject(eo)
				}
				vm.throwException(excVal)
				return false, InterpretRuntimeError, Undefined
			}

			// Call the set trap: handler.set(target, propertyKey, value, receiver)
			trapArgs := []Value{proxy.target, NewString(propName), *valueToSet, *objVal}
			result, err := vm.Call(setTrap, proxy.handler, trapArgs)
			if err != nil {
				if ee, ok := err.(ExceptionError); ok {
					vm.throwException(ee.GetExceptionValue())
					return false, InterpretRuntimeError, Undefined
				}
				// Wrap non-exception Go error
				var excVal Value
				if errCtor, ok := vm.GetGlobal("Error"); ok {
					if res, callErr := vm.Call(errCtor, Undefined, []Value{NewString(err.Error())}); callErr == nil {
						excVal = res
					} else {
						eo := NewObject(vm.ErrorPrototype).AsPlainObject()
						eo.SetOwn("name", NewString("Error"))
						eo.SetOwn("message", NewString(err.Error()))
						excVal = NewValueFromPlainObject(eo)
					}
				} else {
					eo := NewObject(vm.ErrorPrototype).AsPlainObject()
					eo.SetOwn("name", NewString("Error"))
					eo.SetOwn("message", NewString(err.Error()))
					excVal = NewValueFromPlainObject(eo)
				}
				vm.throwException(excVal)
				return false, InterpretRuntimeError, Undefined
			}
			// ECMAScript 10.5.9 invariant validation
			if !result.IsFalsey() {
				target := proxy.target
				if target.Type() == TypeObject {
					targetObj := target.AsPlainObject()
					// Check for non-configurable target properties
					if g, s, _, c, isAccessor := targetObj.GetOwnAccessor(propName); isAccessor {
						// Accessor property invariant
						if !c && s.Type() == TypeUndefined {
							// Non-configurable accessor with undefined setter
							_ = g
							vm.ThrowTypeError("'set' on proxy: trap returned truish for property '" + propName + "' which exists in the proxy target as a non-configurable accessor without a setter")
							return false, InterpretRuntimeError, Undefined
						}
					} else if v, w, _, c, found := targetObj.GetOwnDescriptor(propName); found {
						// Data property invariant
						if !c && !w {
							// Non-configurable, non-writable - must be SameValue
							if !v.StrictlyEquals(*valueToSet) {
								vm.ThrowTypeError("'set' on proxy: trap returned truish for property '" + propName + "' which exists in the proxy target as a non-configurable and non-writable data property with a different value")
								return false, InterpretRuntimeError, Undefined
							}
						}
					}
				}
			}
			return true, InterpretOK, result
		} else {
			// No set trap: per spec, return target.[[Set]](P, V, Receiver)
			// The receiver should be the proxy itself, not the target
			target := proxy.target
			if target.Type() == TypeProxy {
				// Target is also a proxy - recursively call through proxy protocol
				return vm.opSetProp(ip, &target, propName, valueToSet)
			}
			if target.Type() == TypeObject {
				po := target.AsPlainObject()
				// Check for accessor on target (walk prototype chain)
				cur := po
				for cur != nil {
					if _, s, _, _, ok := cur.GetOwnAccessor(propName); ok {
						if s.Type() != TypeUndefined {
							// Call setter with receiver (proxy) as this
							_, err := vm.Call(s, *objVal, []Value{*valueToSet})
							if err != nil {
								if ee, ok := err.(ExceptionError); ok {
									vm.throwException(ee.GetExceptionValue())
									return false, InterpretRuntimeError, Undefined
								}
							}
							return true, InterpretOK, *valueToSet
						}
						// Accessor with no setter - silently fail
						return true, InterpretOK, *valueToSet
					}
					proto := cur.GetPrototype()
					if proto.Type() == TypeObject {
						cur = proto.AsPlainObject()
					} else {
						break
					}
				}
				// Data property - set on target directly
				po.SetOwn(propName, *valueToSet)
				return true, InterpretOK, *valueToSet
			} else if target.Type() == TypeDictObject {
				dict := target.AsDictObject()
				dict.SetOwn(propName, *valueToSet)
				return true, InterpretOK, *valueToSet
			} else if target.Type() == TypeArray {
				// Handle array targets (e.g., setting length)
				arr := target.AsArray()
				if propName == "length" {
					if valueToSet.Type() == TypeIntegerNumber || valueToSet.Type() == TypeFloatNumber {
						newLen := int(AsNumber(*valueToSet))
						arr.SetLength(newLen)
						return true, InterpretOK, *valueToSet
					}
				}
				// Numeric index
				if idx, ok := tryParseArrayIndex(propName); ok {
					arr.Set(idx, *valueToSet)
					return true, InterpretOK, *valueToSet
				}
				return true, InterpretOK, *valueToSet
			} else {
				// Any other target (functions, class constructors, typed
				// arrays, ...): its own ordinary [[Set]]. The receiver is
				// the target rather than the proxy, which differs only for
				// a setter reached on the target's chain.
				return vm.opSetProp(ip, &target, propName, valueToSet)
			}
		}
	}

	// Combined TypeObject checks: module namespace and globalThis
	if objVal.Type() == TypeObject {
		po := AsPlainObject(*objVal)
		// Module Namespace Exotic Object [[Set]] behavior (ECMAScript 10.4.6.9)
		if po != nil && po.IsModuleNamespace() {
			// [[Set]] always returns false; PutValue throws only in strict
			// code (a sloppy script can reach a namespace via import()).
			if !vm.IsInStrictMode() {
				return true, InterpretOK, *valueToSet
			}
			vm.ThrowTypeError(fmt.Sprintf("Cannot assign to read only property '%s' of object '[object Module]'", propName))
			return false, InterpretRuntimeError, Undefined
		}
		if debugOpSetProp {
			fmt.Printf("[DEBUG opSetProp] GlobalObject check: po=%p, vm.GlobalObject=%p, match=%v\n", po, vm.GlobalObject, po == vm.GlobalObject)
		}
		if po == vm.GlobalObject {
			// Check if this property exists as a global in the heap
			if debugOpSetProp {
				_, exists := vm.heap.nameToIndex[propName]
				fmt.Printf("[DEBUG opSetProp] Heap check for %q: exists=%v\n", propName, exists)
			}
			if globalIdx, exists := vm.heap.nameToIndex[propName]; exists {
				// Check if the property is writable before updating
				// Global constants like undefined, NaN, Infinity are non-writable
				i := po.shape.lookupStringField(propName)
				ordinary := false
				if i >= 0 {
					f := po.shape.fields[i]
					ordinary = f.isAccessor // run the setter below
					if !ordinary && !f.writable {
						// Property is non-writable
						// In strict mode, throw TypeError; in non-strict mode, silently fail
						if vm.IsInStrictMode() {
							err := vm.NewTypeError(fmt.Sprintf("Cannot assign to read only property '%s'", propName))
							if excErr, ok := err.(ExceptionError); ok {
								vm.throwException(excErr.GetExceptionValue())
								return false, InterpretRuntimeError, Undefined
							}
						}
						// Non-strict mode: silently succeed without modifying
						return true, InterpretOK, *valueToSet
					}
				} else {
					// No such property yet. A slot in use is a top-level let,
					// const or class of that name, which the new property does
					// not touch; anything on the prototype chain (an inherited
					// setter) or a non-extensible global object also needs the
					// ordinary [[Set]].
					ordinary = vm.heap.IsInitialized(globalIdx) || !po.IsExtensible() || po.Has(propName)
				}
				if !ordinary {
					// Update the property and its heap slot together: identifier
					// reads take the slot, bracket notation the property.
					po.SetOwn(propName, *valueToSet)
					if i < 0 {
						SyncGlobalProperty(po, propName, false)
					} else {
						_ = vm.heap.Set(globalIdx, *valueToSet)
					}
					return true, InterpretOK, *valueToSet
				}
			}
			// If not in heap, we could allocate a new global slot here
			// For now, fall through to normal property setting for new properties on globalThis
		}
	}

	// Per-site inline cache stored on the current chunk (avoids global map lookup).
	siteIP := ip - 5 // OpSetProp is 1 (opcode) + 4 operands, ip is advanced past operands.
	var frame *CallFrame
	if vm.frameCount > 0 {
		frame = &vm.frames[vm.frameCount-1]
	}
	cache := vm.getOrCreatePropInlineCache(frame, siteIP)

	// Handle property setting on function-like values
	switch objVal.Type() {
	case TypeFunction:
		fn := AsFunction(*objVal)
		if fn.Properties == nil {
			fn.Properties = newPropertiesTable()
		}
		// Check for accessor property with a setter first (BEFORE prototype lookup)
		// User-defined static setters named "arguments" or "caller" are allowed
		if _, setter, _, _, ok := fn.Properties.GetOwnAccessor(propName); ok && setter.Type() != TypeUndefined {
			_, err := vm.Call(setter, *objVal, []Value{*valueToSet})
			if err != nil {
				if ee, ok := err.(ExceptionError); ok {
					vm.throwException(ee.GetExceptionValue())
					return false, InterpretRuntimeError, Undefined
				}
				vm.throwException(NewString(err.Error()))
				return false, InterpretRuntimeError, Undefined
			}
			return true, InterpretOK, *valueToSet
		}
		// Check the function's *custom* [[Prototype]] chain (set via
		// Object.setPrototypeOf) for an inherited accessor setter — e.g.
		// chalk's `level` setter defined on a Function-typed prototype.
		if propName != "prototype" && fn.Prototype.Type() != TypeNull && fn.Prototype.Type() != TypeUndefined {
			if handled, ok, status, val := vm.checkCustomProtoChainAccessorSetter(fn.Prototype, propName, objVal, valueToSet); handled {
				return ok, status, val
			}
		}
		// Check Function.prototype for inherited accessor properties (e.g., caller, arguments)
		// Only for strict/arrow/generator/async functions; sloppy regular functions allow setting caller/arguments
		if fn.IsArrowFunction || fn.IsGenerator || fn.IsAsync || (fn.Chunk != nil && fn.Chunk.IsStrict) {
			if handled, ok, status, val := vm.checkFunctionProtoAccessorSetter(propName, objVal, valueToSet); handled {
				return ok, status, val
			}
		}
		// Function intrinsic properties "name" and "length" are non-writable per ECMAScript spec
		// Writes silently fail in non-strict mode, throw TypeError in strict mode
		if propName == "name" || propName == "length" {
			if fn.Chunk != nil && fn.Chunk.IsStrict {
				vm.ThrowTypeError("Cannot assign to read only property '" + propName + "' of function")
				return false, InterpretRuntimeError, Undefined
			}
			// In non-strict mode, silently fail (return the value but don't modify)
			return true, InterpretOK, *valueToSet
		}
		if propName == "prototype" {
			// "prototype" can be non-writable (a class constructor's, or any
			// function's after Object.freeze), and the properties table can be
			// non-extensible before "prototype" has been materialized at all.
			// Both reject the write - silently in sloppy mode, with a TypeError
			// in strict mode.
			if allowed, threw := vm.tableSetAllowed(fn.Properties, keyFromString("prototype"), "prototype"); !allowed {
				if threw {
					return false, InterpretRuntimeError, Undefined
				}
				// A class static field named "prototype" is a
				// [[DefineOwnProperty]], which throws regardless of the
				// surrounding code's strictness - and the compiler routes it
				// through this opcode too. Until the two are distinguished,
				// a class constructor throws either way; an ordinary function
				// gets the sloppy-mode silent rejection.
				if fn.IsClassConstructor {
					vm.ThrowTypeError("Cannot assign to read only property 'prototype' of function")
					return false, InterpretRuntimeError, Undefined
				}
				return true, InterpretOK, *valueToSet
			}
			// Per ECMAScript:
			// - Class constructors: prototype is {writable: false, enumerable: false, configurable: false}
			// - Regular functions: prototype is {writable: true, enumerable: false, configurable: false}
			e, c := false, false
			w := !fn.IsClassConstructor // writable = true for regular functions, false for class constructors
			fn.Properties.DefineOwnProperty("prototype", *valueToSet, &w, &e, &c)
			return true, InterpretOK, *valueToSet
		}
		return vm.setOwnChecked(fn.Properties, propName, *objVal, *valueToSet)
	case TypeClosure:
		closure := AsClosure(*objVal)
		// Use closure's own Properties to avoid sharing with other closures using same FunctionObject
		if closure.Properties == nil {
			closure.Properties = newPropertiesTable()
		}
		// Check for accessor property with a setter first (BEFORE strict mode caller/arguments check)
		// User-defined static setters named "arguments" or "caller" are allowed in classes
		if _, setter, _, _, ok := closure.Properties.GetOwnAccessor(propName); ok && setter.Type() != TypeUndefined {
			_, err := vm.Call(setter, *objVal, []Value{*valueToSet})
			if err != nil {
				if ee, ok := err.(ExceptionError); ok {
					vm.throwException(ee.GetExceptionValue())
					return false, InterpretRuntimeError, Undefined
				}
				var excVal Value
				if errCtor, ok := vm.GetGlobal("Error"); ok {
					if res, callErr := vm.Call(errCtor, Undefined, []Value{NewString(err.Error())}); callErr == nil {
						excVal = res
					} else {
						eo := NewObject(vm.ErrorPrototype).AsPlainObject()
						eo.SetOwn("name", NewString("Error"))
						eo.SetOwn("message", NewString(err.Error()))
						excVal = NewValueFromPlainObject(eo)
					}
				} else {
					eo := NewObject(vm.ErrorPrototype).AsPlainObject()
					eo.SetOwn("name", NewString("Error"))
					eo.SetOwn("message", NewString(err.Error()))
					excVal = NewValueFromPlainObject(eo)
				}
				vm.throwException(excVal)
				return false, InterpretRuntimeError, Undefined
			}
			return true, InterpretOK, *valueToSet
		}
		// Check the closure's *custom* [[Prototype]] chain (set via
		// Object.setPrototypeOf) for an inherited accessor setter — e.g.
		// chalk's `level` setter defined on a Function-typed prototype.
		if propName != "prototype" && closure.GetProto().Type() != TypeNull && closure.GetProto().Type() != TypeUndefined {
			if handled, ok, status, val := vm.checkCustomProtoChainAccessorSetter(closure.GetProto(), propName, objVal, valueToSet); handled {
				return ok, status, val
			}
		}
		// Check Function.prototype for inherited accessor properties (e.g., caller, arguments)
		// Only for strict/arrow/generator/async functions; sloppy regular functions allow setting caller/arguments
		if closure.Fn.IsArrowFunction || closure.Fn.IsGenerator || closure.Fn.IsAsync || (closure.Fn.Chunk != nil && closure.Fn.Chunk.IsStrict) {
			if handled, ok, status, val := vm.checkFunctionProtoAccessorSetter(propName, objVal, valueToSet); handled {
				return ok, status, val
			}
		}
		// Function intrinsic properties "name" and "length" are non-writable per ECMAScript spec
		// Writes silently fail in non-strict mode, throw TypeError in strict mode
		if propName == "name" || propName == "length" {
			if closure.Fn.Chunk != nil && closure.Fn.Chunk.IsStrict {
				vm.ThrowTypeError("Cannot assign to read only property '" + propName + "' of function")
				return false, InterpretRuntimeError, Undefined
			}
			// In non-strict mode, silently fail (return the value but don't modify)
			return true, InterpretOK, *valueToSet
		}
		if propName == "prototype" {
			// "prototype" can be non-writable (a class constructor's, or any
			// function's after Object.freeze), and the properties table can be
			// non-extensible before "prototype" has been materialized at all.
			// Both reject the write - silently in sloppy mode, with a TypeError
			// in strict mode.
			if allowed, threw := vm.tableSetAllowed(closure.Properties, keyFromString("prototype"), "prototype"); !allowed {
				if threw {
					return false, InterpretRuntimeError, Undefined
				}
				// A class static field named "prototype" is a
				// [[DefineOwnProperty]], which throws regardless of the
				// surrounding code's strictness - and the compiler routes it
				// through this opcode too. Until the two are distinguished,
				// a class constructor throws either way; an ordinary function
				// gets the sloppy-mode silent rejection.
				if closure.Fn.IsClassConstructor {
					vm.ThrowTypeError("Cannot assign to read only property 'prototype' of function")
					return false, InterpretRuntimeError, Undefined
				}
				return true, InterpretOK, *valueToSet
			}
			// Per ECMAScript:
			// - Class constructors: prototype is {writable: false, enumerable: false, configurable: false}
			// - Regular functions: prototype is {writable: true, enumerable: false, configurable: false}
			e, c := false, false
			w := !closure.Fn.IsClassConstructor // writable = true for regular functions, false for class constructors
			closure.Properties.DefineOwnProperty("prototype", *valueToSet, &w, &e, &c)
			return true, InterpretOK, *valueToSet
		}
		return vm.setOwnChecked(closure.Properties, propName, *objVal, *valueToSet)
	case TypeNativeFunctionWithProps:
		nfp := objVal.AsNativeFunctionWithProps()
		if nfp != nil {
			// name and length are non-writable intrinsic properties — silently ignore writes
			// unless they've been deleted (then user can redefine via Properties)
			if propName == "name" && !nfp.DeletedName {
				return true, InterpretOK, *valueToSet
			}
			if propName == "length" && !nfp.DeletedLength {
				return true, InterpretOK, *valueToSet
			}
			if nfp.Properties == nil {
				nfp.Properties = newPropertiesTable()
			}
			return vm.setOwnChecked(nfp.Properties, propName, *objVal, *valueToSet)
		}
	case TypeNativeFunction:
		nf := objVal.AsNativeFunction()
		if nf != nil {
			// name and length are non-writable intrinsic properties — silently ignore writes
			if propName == "name" && !nf.DeletedName {
				return true, InterpretOK, *valueToSet
			}
			if propName == "length" && !nf.DeletedLength {
				return true, InterpretOK, *valueToSet
			}
			if nf.Properties == nil {
				nf.Properties = newPropertiesTable()
			}
			return vm.setOwnChecked(nf.Properties, propName, *objVal, *valueToSet)
		}
	}

	// Bound functions: check Function.prototype accessor setters, then store on Properties
	if objVal.Type() == TypeBoundFunction {
		if handled, ok, status, val := vm.checkFunctionProtoAccessorSetter(propName, objVal, valueToSet); handled {
			return ok, status, val
		}
		bf := objVal.AsBoundFunction()
		if bf.Properties != nil {
			return vm.setOwnChecked(bf.Properties, propName, *objVal, *valueToSet)
		}
		return true, InterpretOK, *valueToSet
	}

	// Async native functions: check Function.prototype accessor setters
	if objVal.Type() == TypeAsyncNativeFunction {
		if handled, ok, status, val := vm.checkFunctionProtoAccessorSetter(propName, objVal, valueToSet); handled {
			return ok, status, val
		}
		// For other properties, silently succeed (no own property storage on these types)
		return true, InterpretOK, *valueToSet
	}

	// Handle primitives: coerce to temp object and walk prototype chain for setters
	// Per ES spec 6.2.3.2 PutValue: primitives are coerced to objects for property assignment
	if !objVal.IsObject() {
		var proto Value
		switch objVal.Type() {
		case TypeIntegerNumber, TypeFloatNumber:
			proto = vm.NumberPrototype
		case TypeString:
			proto = vm.StringPrototype
		case TypeBoolean:
			proto = vm.BooleanPrototype
		case TypeSymbol:
			proto = vm.SymbolPrototype
		case TypeBigInt:
			proto = vm.BigIntPrototype
		default:
			// null, undefined, or other non-object types - throw TypeError
			vm.ThrowTypeError(fmt.Sprintf("Cannot set property '%s' on %s", propName, objVal.TypeName()))
			return false, InterpretRuntimeError, Undefined
		}

		// Walk prototype chain looking for setters or proxy traps
		propKeyHash := keyFromString(propName).hash()
		current := proto
		for current.Type() != TypeNull && current.Type() != TypeUndefined {
			if current.Type() == TypeProxy {
				// Found a proxy in the chain - invoke its set trap
				proxy := current.AsProxy()
				if !proxy.Revoked {
					// getInheritedGeneric (not getOwnGeneric): GetMethod(handler,
					// "set") per spec counts an inherited trap too - see the
					// other "set" trap sites in this file for the full
					// rationale.
					if setTrap, ok := vm.getInheritedGeneric(proxy.handler, "set"); ok && setTrap.IsCallable() {
						// Call the set trap: trap(target, property, value, receiver)
						// receiver is the original primitive coerced to object
						trapArgs := []Value{proxy.Target(), NewString(propName), *valueToSet, *objVal}
						if _, err := vm.Call(setTrap, proxy.handler, trapArgs); err != nil {
							// A throwing set trap must propagate, not be
							// discarded. This used to fall through to the
							// `continue walking` step below and then to the
							// "no setter found - silently succeed" return at
							// the bottom, so `"s".y = 1` with a throwing trap
							// on String.prototype's [[Prototype]] reported
							// success and swallowed the exception - while the
							// identical shape on an object base threw
							// correctly. Same false-success family as
							// paserati#65.
							vm.throwFromCallError(err)
							return false, InterpretRuntimeError, Undefined
						}
						// Trap ran: the Proxy's [[Set]] governs, stop walking.
						return true, InterpretOK, *valueToSet
					}
				}
			}
			if current.Type() == TypeObject {
				po := current.AsPlainObject()
				// Check for setter in the setters map
				if po.setters != nil {
					if setter, hasSetter := po.setters[propKeyHash]; hasSetter && setter.IsCallable() {
						// Invoke setter with the primitive as 'this'
						if _, err := vm.Call(setter, *objVal, []Value{*valueToSet}); err != nil {
							// Propagate rather than discard - see the matching
							// comment in the Proxy branch above. Falling
							// through here also kept walking the prototype
							// chain past a setter that had already run and
							// thrown, instead of stopping at it.
							vm.throwFromCallError(err)
							return false, InterpretRuntimeError, Undefined
						}
						return true, InterpretOK, *valueToSet
					}
				}
				current = po.prototype
			} else if current.Type() == TypeProxy {
				// Already handled above (set trap checked); continue walking
				// past it via the generic [[Prototype]] step.
				current = vm.prototypeOf(current)
			} else if current.IsObject() {
				// Non-PlainObject link (Array, DictObject, ...): this VM's
				// model doesn't attach setters to those directly, so just
				// keep walking the chain instead of stopping here.
				current = vm.prototypeOf(current)
			} else {
				break
			}
		}

		// No setter found: OrdinarySet with a primitive receiver fails
		// (the receiver is not an object), which PutValue reports only in
		// strict code. Sloppy code drops the write.
		if vm.IsInStrictMode() {
			vm.ThrowTypeError(fmt.Sprintf("Cannot create property '%s' on %s", propName, objVal.TypeName()))
			return false, InterpretRuntimeError, Undefined
		}
		return true, InterpretOK, *valueToSet
	}

	// --- INLINE CACHE CHECK FOR PROPERTY WRITES (PlainObjects only) ---
	if objVal.Type() == TypeObject {
		if debugOpSetProp {
			fmt.Printf("[DEBUG opSetProp] Object type is TypeObject, entering PlainObject path\n")
		}
		po := AsPlainObject(*objVal)

		// Try cache lookup for existing property write (check accessor/writable flags)
		if entry, hit := cache.lookupEntry(po.shape, propName); hit {
			if debugOpSetProp {
				fmt.Printf("[DEBUG opSetProp] Cache HIT for prop=%q: shape=%p, offset=%d, writable=%v, isAccessor=%v\n",
					propName, po.shape, entry.offset, entry.writable, entry.isAccessor)
			}
			// Cache hit! Check if this is an existing property update (fast path)
			vm.cacheStats.totalHits++
			switch cache.state {
			case CacheStateMonomorphic:
				vm.cacheStats.monomorphicHits++
			case CacheStatePolymorphic:
				vm.cacheStats.polymorphicHits++
			case CacheStateMegamorphic:
				vm.cacheStats.megamorphicHits++
			}

			// Accessor? Defer to slow path to call setter
			if !entry.isAccessor && entry.writable {
				if entry.offset < len(po.properties) {
					if debugOpSetProp {
						fmt.Printf("[DEBUG opSetProp] Cache hit fast path for property %q, writable=%v\n", propName, entry.writable)
					}
					po.properties[entry.offset] = *valueToSet
					return true, InterpretOK, *valueToSet
				}
			}
			// Cache was stale or property layout changed, fall through to slow path
			if debugOpSetProp {
				fmt.Printf("[DEBUG opSetProp] Cache hit but not taking fast path: isAccessor=%v, writable=%v\n", entry.isAccessor, entry.writable)
			}
		}

		// Cache miss or new property
		vm.cacheStats.totalMisses++

		// Normal property setting with accessor awareness
		originalShape := po.shape
		// Check for accessor in prototype chain (not just own properties)
		if debugOpSetProp {
			fmt.Printf("[DEBUG opSetProp setter check] propName=%q\n", propName)
		}

		// Per ECMAScript 10.1.9 OrdinarySet: check receiver's own property first.
		// If receiver has an own DATA property, skip prototype accessor walk entirely.
		hasOwnDataProperty := false
		if i := po.shape.lookupStringField(propName); i >= 0 {
			f := po.shape.fields[i]
			if !f.isAccessor {
				hasOwnDataProperty = true
			}
		}

		// Walk prototype chain looking for setter (only if receiver doesn't have own data property)
		current := po
		for !hasOwnDataProperty && current != nil {
			if _, s, _, _, ok := current.GetOwnAccessor(propName); ok {
				if debugOpSetProp {
					fmt.Printf("[DEBUG opSetProp] GetOwnAccessor found accessor for %q, setter type=%s\n", propName, s.Type().String())
				}
				if s.Type() != TypeUndefined {
					if debugOpSetProp {
						fmt.Printf("[DEBUG opSetProp] Invoking setter for %q with value=%v\n", propName, *valueToSet)
					}
					// Call setter with this=objVal (original object, not prototype)
					_, err := vm.Call(s, *objVal, []Value{*valueToSet})
					if err != nil {
						// Propagate as VM exception
						if ee, ok := err.(ExceptionError); ok {
							vm.throwException(ee.GetExceptionValue())
							return false, InterpretRuntimeError, Undefined
						}
						// Wrap non-exception Go error into a proper JS Error instance and throw
						var excVal Value
						if errCtor, ok := vm.GetGlobal("Error"); ok {
							if res, callErr := vm.Call(errCtor, Undefined, []Value{NewString(err.Error())}); callErr == nil {
								excVal = res
							} else {
								eo := NewObject(vm.ErrorPrototype).AsPlainObject()
								eo.SetOwn("name", NewString("Error"))
								eo.SetOwn("message", NewString(err.Error()))
								excVal = NewValueFromPlainObject(eo)
							}
						} else {
							eo := NewObject(vm.ErrorPrototype).AsPlainObject()
							eo.SetOwn("name", NewString("Error"))
							eo.SetOwn("message", NewString(err.Error()))
							excVal = NewValueFromPlainObject(eo)
						}
						vm.throwException(excVal)
						return false, InterpretRuntimeError, Undefined
					}
					// If setter handled, return original value per JS semantics (assignment expr yields RHS)
					if debugOpSetProp {
						fmt.Printf("[DEBUG opSetProp] Setter invoked successfully\n")
					}
					return true, InterpretOK, *valueToSet
				}
				// No setter: throw TypeError in strict mode, silently fail in non-strict
				if debugOpSetProp {
					fmt.Printf("[DEBUG opSetProp] Setter is undefined\n")
				}
				if vm.IsInStrictMode() {
					err := vm.NewTypeError(fmt.Sprintf("Cannot set property '%s' which has only a getter", propName))
					if excErr, ok := err.(ExceptionError); ok {
						vm.throwException(excErr.GetExceptionValue())
						return false, InterpretRuntimeError, Undefined
					}
				}
				return true, InterpretOK, *valueToSet
			}

			// Move up the prototype chain
			protoVal := current.GetPrototype()
			// Non-PlainObject prototypes (Array, Function, DictObject, ...) can't hold
			// accessors via this shape-based lookup; stop walking rather than panic.
			if protoVal.Type() != TypeObject {
				break
			}
			current = protoVal.AsPlainObject()
		}
		// OrdinarySet: a key not owned by po and not found on the plain
		// prototypes before a Proxy is the proxy's to set, with po as the
		// receiver (its set trap, or the target's [[Set]]).
		if ProxySetHook != nil && po.shape.lookupStringField(propName) < 0 {
			if pv := plainChainProxyFor(po, keyFromString(propName)); pv.Type() == TypeProxy {
				ok, err := ProxySetHook(vm, pv, propName, *valueToSet, *objVal)
				if err != nil {
					vm.throwFromCallError(err)
					return false, InterpretRuntimeError, Undefined
				}
				if !ok && vm.IsInStrictMode() {
					err := vm.NewTypeError(fmt.Sprintf("Cannot assign to property '%s'", propName))
					if excErr, ok := err.(ExceptionError); ok {
						vm.throwException(excErr.GetExceptionValue())
						return false, InterpretRuntimeError, Undefined
					}
				}
				return true, InterpretOK, *valueToSet
			}
		}

		// Data property path
		if debugOpSetProp {
			fmt.Printf("[DEBUG opSetProp] No accessor found, using data property path\n")
		}

		// Check if property exists on object or prototype and is non-writable
		propertyExists := false
		if i := po.shape.lookupStringField(propName); i >= 0 {
			f := po.shape.fields[i]
			propertyExists = true
			if !f.writable {
				// Property exists but is not writable
				// In strict mode, throw TypeError; in non-strict mode, silently fail
				if vm.IsInStrictMode() {
					err := vm.NewTypeError(fmt.Sprintf("Cannot assign to read only property '%s'", propName))
					if excErr, ok := err.(ExceptionError); ok {
						vm.throwException(excErr.GetExceptionValue())
						return false, InterpretRuntimeError, Undefined
					}
				}
				// Non-strict mode: silently succeed without modifying
				return true, InterpretOK, *valueToSet
			}
		}

		// If property doesn't exist on object, check prototype chain for non-writable data property
		// Per ECMAScript spec, you cannot shadow a non-writable property from prototype
		if !propertyExists {
			protoChain := po.GetPrototype()
			for protoChain.Type() == TypeObject {
				protoObj := protoChain.AsPlainObject()
				if protoObj == nil {
					break
				}
				// Check if property exists on this prototype
				if i := protoObj.shape.lookupStringField(propName); i >= 0 {
					f := protoObj.shape.fields[i]
					// Found property on prototype
					if !f.isAccessor && !f.writable {
						// Non-writable data property on prototype - cannot shadow it
						// In strict mode, throw TypeError; in non-strict mode, silently fail
						if vm.IsInStrictMode() {
							err := vm.NewTypeError(fmt.Sprintf("Cannot assign to read only property '%s'", propName))
							if excErr, ok := err.(ExceptionError); ok {
								vm.throwException(excErr.GetExceptionValue())
								return false, InterpretRuntimeError, Undefined
							}
						}
						// Non-strict mode: silently succeed without modifying
						return true, InterpretOK, *valueToSet
					}
				}
				protoChain = protoObj.GetPrototype()
			}
		}

		// Check if we're trying to add a new property to a non-extensible object
		if !propertyExists && !po.IsExtensible() {
			if vm.IsInStrictMode() {
				err := vm.NewTypeError(fmt.Sprintf("Cannot add property '%s', object is not extensible", propName))
				if excErr, ok := err.(ExceptionError); ok {
					vm.throwException(excErr.GetExceptionValue())
					return false, InterpretRuntimeError, Undefined
				}
			}
			// Non-strict mode: silently fail
			return true, InterpretOK, *valueToSet
		}

		po.SetOwn(propName, *valueToSet)

		// Update cache if shape didn't change (existing property)
		// or if shape changed (new property added)
		if i := po.shape.lookupStringField(propName); i >= 0 {
			field := po.shape.fields[i]
			cache.updateCache(po.shape, propName, field.offset, field.isAccessor, field.writable)
		}

		// If shape changed significantly, we might want to invalidate related caches
		// This is a trade-off between cache accuracy and performance
		if originalShape != po.shape {
			// Shape transition occurred - could invalidate other caches
			// For now, just update this cache
		}
		return true, InterpretOK, *valueToSet
	}

	// --- Fallback for DictObject (no caching) ---
	// Set property on DictObject or PlainObject
	if debugOpSetProp {
		fmt.Printf("[DEBUG opSetProp] Entering fallback path, objType=%d\n", objVal.Type())
	}
	switch objVal.Type() {
	case TypeArray:
		return vm.arraySetNamed(objVal.AsArray(), objVal, propName, valueToSet)
	case TypeDictObject:
		if debugOpSetProp {
			fmt.Printf("[DEBUG opSetProp] Fallback: TypeDictObject path\n")
		}
		d := AsDictObject(*objVal)
		// Check if property exists
		_, exists := d.GetOwn(propName)
		// Check if we're trying to add a new property to a non-extensible object
		if !exists && !d.IsExtensible() {
			if vm.IsInStrictMode() {
				err := vm.NewTypeError(fmt.Sprintf("Cannot add property '%s', object is not extensible", propName))
				if excErr, ok := err.(ExceptionError); ok {
					vm.throwException(excErr.GetExceptionValue())
					return false, InterpretRuntimeError, Undefined
				}
			}
			return true, InterpretOK, *valueToSet
		}
		d.SetOwn(propName, *valueToSet)
	case TypeArguments:
		// Every key goes through the arguments object's [[Set]]: indices
		// (write-through while mapped), length, callee (strict mode's is a
		// throwing accessor), and named properties - with redefined
		// attributes, freeze and preventExtensions respected (paserati#535).
		argObj := objVal.AsArguments()
		if err := vm.argumentsSet(argObj, propName, *valueToSet, vm.IsInStrictMode()); err != nil {
			if excErr, ok := err.(ExceptionError); ok {
				vm.throwException(excErr.GetExceptionValue())
				return false, InterpretRuntimeError, Undefined
			}
			vm.ThrowTypeError(err.Error())
			if !vm.unwinding {
				return false, InterpretOK, Undefined
			}
			return false, InterpretRuntimeError, Undefined
		}
		return true, InterpretOK, *valueToSet
	case TypeTypedArray:
		if debugOpSetProp {
			fmt.Printf("[DEBUG opSetProp] TypeTypedArray case matched, propName=%q\n", propName)
		}
		ta := objVal.AsTypedArray()
		if ta == nil {
			return true, InterpretOK, *valueToSet
		}
		// 10.4.5.5 [[Set]]: a canonical numeric index string (including
		// "-0", "1.5", "-1", "Infinity") never reaches the ordinary path -
		// TypedArraySetElement converts the value (observable) and writes
		// only a valid integer index.
		if idx, ok := CanonicalNumericIndexString(propName); ok {
			if !vm.typedArraySetForInterpreter(ta, idx, *valueToSet) {
				return false, InterpretRuntimeError, Undefined
			}
		} else {
			// Non-index property - an ordinary own property on the side
			// table, with the same inherited-accessor precedence and
			// writability/extensibility checks as the other exotic kinds.
			if debugOpSetProp {
				fmt.Printf("[DEBUG opSetProp] Setting own property on TypedArray: %q = %v\n", propName, *valueToSet)
			}
			return vm.setSideTableProp(objVal, propName, valueToSet)
		}
		return true, InterpretOK, *valueToSet
	case TypeRegExp:
		// RegExp objects can have user-defined properties
		regex := objVal.AsRegExpObject()
		if regex != nil {
			// Handle lastIndex specially - it's stored on the internal RegExpObject
			if propName == "lastIndex" {
				if !regex.LastIndexWritable() {
					if vm.IsInStrictMode() {
						vm.ThrowTypeError("Cannot assign to read only property 'lastIndex'")
						return false, InterpretRuntimeError, Undefined
					}
					return true, InterpretOK, *valueToSet
				}
				regex.SetLastIndexValue(*valueToSet)
				return true, InterpretOK, *valueToSet
			}
			// An inherited accessor on the [[Prototype]] chain wins over
			// creating an own property: without this, `re.global = x` (whose
			// accessor on RegExp.prototype is getter-only) silently stored a
			// shadowing own data property, which test262's
			// verifyNotWritable checks reject. TypeObject's set path has
			// always done this walk; the side-table kinds went straight to
			// setOwnChecked, whose only accessor awareness is the OWN table's.
			ownExists := regex.Properties != nil && regex.Properties.HasOwn(propName)
			if !ownExists {
				if handled, ok, status, val := vm.checkCustomProtoChainAccessorSetter(vm.PrototypeOf(*objVal), propName, objVal, valueToSet); handled {
					return ok, status, val
				}
			}
			if regex.Properties == nil {
				regex.Properties = newPropertiesTable()
			}
			return vm.setOwnChecked(regex.Properties, propName, *objVal, *valueToSet)
		}
		return true, InterpretOK, *valueToSet
	case TypeMap:
		// Map objects can have user-defined properties
		mapObj := objVal.AsMap()
		if mapObj != nil {
			// Same inherited-accessor precedence as the RegExp case above.
			if handled, ok, status, val := vm.checkCustomProtoChainAccessorSetter(vm.PrototypeOf(*objVal), propName, objVal, valueToSet); handled {
				return ok, status, val
			}
			if mapObj.Properties == nil {
				mapObj.Properties = newPropertiesTable()
			}
			return vm.setOwnChecked(mapObj.Properties, propName, *objVal, *valueToSet)
		}
		return true, InterpretOK, *valueToSet
	case TypeSet:
		// Set objects can have user-defined properties
		setObj := objVal.AsSet()
		if setObj != nil {
			// Same inherited-accessor precedence as the RegExp case above.
			if handled, ok, status, val := vm.checkCustomProtoChainAccessorSetter(vm.PrototypeOf(*objVal), propName, objVal, valueToSet); handled {
				return ok, status, val
			}
			if setObj.Properties == nil {
				setObj.Properties = newPropertiesTable()
			}
			return vm.setOwnChecked(setObj.Properties, propName, *objVal, *valueToSet)
		}
		return true, InterpretOK, *valueToSet
	case TypePromise:
		// Promise objects can have user-defined properties (e.g. a subclass
		// constructor doing `this.foo = 1` after super()).
		promiseObj := objVal.AsPromise()
		if promiseObj != nil {
			// Same inherited-accessor precedence as the RegExp case above.
			if handled, ok, status, val := vm.checkCustomProtoChainAccessorSetter(vm.PrototypeOf(*objVal), propName, objVal, valueToSet); handled {
				return ok, status, val
			}
			if promiseObj.Properties == nil {
				promiseObj.Properties = newPropertiesTable()
			}
			return vm.setOwnChecked(promiseObj.Properties, propName, *objVal, *valueToSet)
		}
		return true, InterpretOK, *valueToSet
	case TypeArrayBuffer, TypeSharedArrayBuffer, TypeDataView, TypeWeakMap, TypeWeakSet,
		TypeWeakRef, TypeFinalizationRegistry, TypeGenerator, TypeAsyncGenerator:
		// Ordinary objects apart from their internal slots: user properties
		// live on the side table. DataView, the weak collections, WeakRef,
		// FinalizationRegistry and generators used to fall to the default
		// branch below and drop the write (paserati#529).
		return vm.setSideTableProp(objVal, propName, valueToSet)
	default:
		// Check if value is a PlainObject (TypeObject)
		if objVal.Type() != TypeObject {
			// Cannot set properties on non-PlainObject types in strict mode
			if vm.IsInStrictMode() {
				err := vm.NewTypeError(fmt.Sprintf("Cannot create property '%s' on %s '%v'", propName, objVal.TypeName(), objVal))
				if excErr, ok := err.(ExceptionError); ok {
					vm.throwException(excErr.GetExceptionValue())
					return false, InterpretRuntimeError, Undefined
				}
			}
			// In non-strict mode, silently fail
			return true, InterpretOK, *valueToSet
		}
		po := AsPlainObject(*objVal)
		// Check if property exists
		propertyExists := false
		if i := po.shape.lookupStringField(propName); i >= 0 {
			f := po.shape.fields[i]
			propertyExists = true
			if !f.writable {
				// Property exists but is not writable - throw TypeError
				err := vm.NewTypeError(fmt.Sprintf("Cannot assign to read only property '%s'", propName))
				if excErr, ok := err.(ExceptionError); ok {
					vm.throwException(excErr.GetExceptionValue())
					return false, InterpretRuntimeError, Undefined
				}
			}
		}
		// Check if we're trying to add a new property to a non-extensible object
		if !propertyExists && !po.IsExtensible() {
			if vm.IsInStrictMode() {
				err := vm.NewTypeError(fmt.Sprintf("Cannot add property '%s', object is not extensible", propName))
				if excErr, ok := err.(ExceptionError); ok {
					vm.throwException(excErr.GetExceptionValue())
					return false, InterpretRuntimeError, Undefined
				}
			}
			return true, InterpretOK, *valueToSet
		}
		po.SetOwn(propName, *valueToSet)
	}

	return true, InterpretOK, *valueToSet
}

// opSetPropSymbol handles setting a symbol-keyed property on an object with IC support.
func (vm *VM) opSetPropSymbol(ip int, objVal *Value, symKey Value, valueToSet *Value) (bool, InterpretResult, Value) {
	// Handle Proxy objects first
	if objVal.Type() == TypeProxy {
		proxy := objVal.AsProxy()
		if proxy.Revoked {
			// Proxy is revoked, throw TypeError
			var excVal Value
			if typeErrCtor, ok := vm.GetGlobal("TypeError"); ok {
				if res, callErr := vm.Call(typeErrCtor, Undefined, []Value{NewString("Cannot set property on a revoked Proxy")}); callErr == nil {
					excVal = res
				}
			}
			if excVal.Type() == 0 {
				eo := NewObject(vm.ErrorPrototype).AsPlainObject()
				eo.SetOwn("name", NewString("TypeError"))
				eo.SetOwn("message", NewString("Cannot set property on a revoked Proxy"))
				excVal = NewValueFromPlainObject(eo)
			}
			vm.throwException(excVal)
			return false, InterpretRuntimeError, Undefined
		}

		// Check if handler has a set trap. getInheritedGeneric (not
		// getOwnGeneric): GetMethod(handler, "set") per spec counts an
		// inherited trap too.
		setTrap, ok := vm.getInheritedGeneric(proxy.handler, "set")
		if ok && setTrap.IsCallable() {
			// Call the set trap: handler.set(target, propertyKey, value, receiver)
			trapArgs := []Value{proxy.target, symKey, *valueToSet, *objVal}
			result, err := vm.Call(setTrap, proxy.handler, trapArgs)
			if err != nil {
				if ee, ok := err.(ExceptionError); ok {
					vm.throwException(ee.GetExceptionValue())
					return false, InterpretRuntimeError, Undefined
				}
				// Wrap non-exception Go error
				var excVal Value
				if errCtor, ok := vm.GetGlobal("Error"); ok {
					if res, callErr := vm.Call(errCtor, Undefined, []Value{NewString(err.Error())}); callErr == nil {
						excVal = res
					} else {
						eo := NewObject(vm.ErrorPrototype).AsPlainObject()
						eo.SetOwn("name", NewString("Error"))
						eo.SetOwn("message", NewString(err.Error()))
						excVal = NewValueFromPlainObject(eo)
					}
				} else {
					eo := NewObject(vm.ErrorPrototype).AsPlainObject()
					eo.SetOwn("name", NewString("Error"))
					eo.SetOwn("message", NewString(err.Error()))
					excVal = NewValueFromPlainObject(eo)
				}
				vm.throwException(excVal)
				return false, InterpretRuntimeError, Undefined
			}
			return true, InterpretOK, result
		} else {
			// No set trap: per spec, return target.[[Set]](P, V, Receiver) -
			// mirrors opSetProp's own string-key TypeProxy recursion just
			// above in this file (this symbol-key sibling never got the
			// same fix): a target that is itself a Proxy used to fall
			// straight to the `else { return true, InterpretOK,
			// *valueToSet }` below and silently do nothing (not even
			// write), instead of resolving through that inner proxy's own
			// trap-or-fallback.
			target := proxy.target
			if target.Type() == TypeProxy {
				return vm.opSetPropSymbol(ip, &target, symKey, valueToSet)
			}
			if target.Type() == TypeObject {
				po := target.AsPlainObject()
				key := NewSymbolKey(symKey)
				// Check for accessor first
				if _, s, _, _, ok := po.GetOwnAccessorByKey(key); ok {
					if s.Type() != TypeUndefined {
						_, err := vm.Call(s, target, []Value{*valueToSet})
						if err != nil {
							if ee, ok := err.(ExceptionError); ok {
								vm.throwException(ee.GetExceptionValue())
								return false, InterpretRuntimeError, Undefined
							}
							var excVal Value
							if errCtor, ok := vm.GetGlobal("Error"); ok {
								if res, callErr := vm.Call(errCtor, Undefined, []Value{NewString(err.Error())}); callErr == nil {
									excVal = res
								} else {
									eo := NewObject(vm.ErrorPrototype).AsPlainObject()
									eo.SetOwn("name", NewString("Error"))
									eo.SetOwn("message", NewString(err.Error()))
									excVal = NewValueFromPlainObject(eo)
								}
							} else {
								eo := NewObject(vm.ErrorPrototype).AsPlainObject()
								eo.SetOwn("name", NewString("Error"))
								eo.SetOwn("message", NewString(err.Error()))
								excVal = NewValueFromPlainObject(eo)
							}
							vm.throwException(excVal)
							return false, InterpretRuntimeError, Undefined
						}
						return true, InterpretOK, *valueToSet
					}
				}
				// Data property
				po.DefineOwnPropertyByKey(key, *valueToSet, nil, nil, nil)
				return true, InterpretOK, *valueToSet
			} else {
				// Any other target (functions, class constructors, typed
				// arrays, ...): its own ordinary [[Set]]. The receiver is
				// the target rather than the proxy, which differs only for
				// a setter reached on the target's chain.
				return vm.opSetPropSymbol(ip, &target, symKey, valueToSet)
			}
		}
	}

	// Module Namespace Exotic Object [[Set]] behavior (ECMAScript 10.4.6.9)
	// [[Set]] on a namespace always returns false, which throws TypeError in strict mode
	if objVal.Type() == TypeObject {
		po := objVal.AsPlainObject()
		if po != nil && po.IsModuleNamespace() {
			// [[Set]] always returns false for namespace objects; PutValue
			// throws only in strict code (import() reaches sloppy scripts).
			if !vm.IsInStrictMode() {
				return true, InterpretOK, *valueToSet
			}
			vm.ThrowTypeError(fmt.Sprintf("Cannot assign to read only property '%s' of object '[object Module]'", symKey.ToString()))
			return false, InterpretRuntimeError, Undefined
		}
	}

	// Handle RegExp objects - they can have symbol properties
	if objVal.Type() == TypeRegExp {
		regex := objVal.AsRegExpObject()
		if regex != nil {
			if regex.Properties == nil {
				regex.Properties = newPropertiesTable()
			}
			return vm.setOwnCheckedByKey(regex.Properties, NewSymbolKey(symKey), *objVal, *valueToSet)
		}
		return true, InterpretOK, *valueToSet
	}

	// Function objects: store symbol properties on their Properties object
	if objVal.Type() == TypeFunction {
		funcObj := objVal.AsFunction()
		if funcObj.Properties == nil {
			funcObj.Properties = newPropertiesTable()
		}
		return vm.setOwnCheckedByKey(funcObj.Properties, NewSymbolKey(symKey), *objVal, *valueToSet)
	}

	// Closure objects: store symbol properties on their Properties object
	if objVal.Type() == TypeClosure {
		closure := objVal.AsClosure()
		if closure.Properties == nil {
			closure.Properties = newPropertiesTable()
		}
		return vm.setOwnCheckedByKey(closure.Properties, NewSymbolKey(symKey), *objVal, *valueToSet)
	}

	// Array objects: store symbol properties directly on the array. A
	// symbol-keyed accessor defined via Object.defineProperty(arr, sym,
	// {get, set}) takes priority over the plain symbolProps slot, mirroring
	// the named-property write path and this function's own RegExp/Proxy
	// branches above - see ArrayObject.GetOwnSymbolAccessor and
	// ArrayDefineOwnSymbolProperty (array_props.go).
	if objVal.Type() == TypeArray {
		arr := objVal.AsArray()
		if arr != nil {
			sym := symKey.AsSymbolObject()
			if sym != nil {
				if arr.HasSymbolAccessors() {
					if _, setter, _, _, ok := arr.GetOwnSymbolAccessor(sym); ok {
						if setter.Type() != TypeUndefined {
							_, err := vm.Call(setter, *objVal, []Value{*valueToSet})
							if err != nil {
								if ee, ok := err.(ExceptionError); ok {
									vm.throwException(ee.GetExceptionValue())
									return false, InterpretRuntimeError, Undefined
								}
								vm.ThrowTypeError(err.Error())
								return false, InterpretRuntimeError, Undefined
							}
						}
						// A getter-only accessor silently swallows the write in
						// sloppy mode, matching ArrayPrototypeSetterFor's
						// identical rule for a named-property accessor.
						return true, InterpretOK, *valueToSet
					}
				}
				arr.SetSymbolProp(sym, *valueToSet)
			}
		}
		return true, InterpretOK, *valueToSet
	}

	// Every remaining exotic kind that keeps its ordinary own properties in
	// a lazily-allocated side table (OwnPropertiesTable/
	// EnsureOwnPropertiesTable, pkg/vm/properties_table.go, via
	// ownPropertiesSlot) shares this one branch - Map/Set/Promise here
	// alongside BoundFunction/NativeFunctionWithProps/NativeFunction, which
	// (unlike TypeFunction/TypeClosure/TypeRegExp just above) had no
	// explicit case at all. A symbol-keyed bracket assignment
	// (obj[sym] = v) on any of these silently did nothing - falling all
	// the way through to the "ignore symbol set" branch below - even
	// though the equivalent string-keyed assignment (opSetProp, called by
	// OpSetIndex's outer switch) already writes into the exact same table.
	switch objVal.Type() {
	case TypeMap, TypeSet, TypePromise, TypeBoundFunction, TypeNativeFunctionWithProps, TypeNativeFunction,
		TypeTypedArray, TypeArrayBuffer, TypeSharedArrayBuffer, TypeDataView, TypeWeakMap, TypeWeakSet,
		TypeWeakRef, TypeFinalizationRegistry, TypeGenerator, TypeAsyncGenerator:
		if props := EnsureOwnPropertiesTable(*objVal); props != nil {
			return vm.setOwnCheckedByKey(props, NewSymbolKey(symKey), *objVal, *valueToSet)
		}
		return true, InterpretOK, *valueToSet
	}

	// Only PlainObject supports symbol keys for now
	if objVal.Type() != TypeObject {
		// DictObject or others: ignore symbol set (non-strict semantics)
		if debugVM {
			fmt.Printf("[DBG opSetPropSymbol] Ignoring symbol set on non-PlainObject type=%s\n", objVal.TypeName())
		}
		return true, InterpretOK, *valueToSet
	}

	po := AsPlainObject(*objVal)
	if debugVM {
		fmt.Printf("[DBG opSetPropSymbol] Setting symbol on obj=%p, symbol=%s\n", po, symKey.AsSymbol())
	}

	// Per-site cache keyed by symbol identity
	cacheKey := generateSymbolCacheKey(ip, symKey)
	cache, exists := vm.propCache[cacheKey]
	if !exists {
		cache = &PropInlineCache{state: CacheStateUninitialized}
		vm.propCache[cacheKey] = cache
	}

	// Fast path: cache hit
	symPropName := symKey.ToString() // Use symbol string representation for cache key
	if entry, hit := cache.lookupEntry(po.shape, symPropName); hit {
		vm.cacheStats.totalHits++
		switch cache.state {
		case CacheStateMonomorphic:
			vm.cacheStats.monomorphicHits++
		case CacheStatePolymorphic:
			vm.cacheStats.polymorphicHits++
		case CacheStateMegamorphic:
			vm.cacheStats.megamorphicHits++
		}

		if entry.isAccessor {
			// Accessor: call setter if present
			if _, s, _, _, ok := po.GetOwnAccessorByKey(NewSymbolKey(symKey)); ok && s.Type() != TypeUndefined {
				_, err := vm.Call(s, *objVal, []Value{*valueToSet})
				if err != nil {
					if ee, ok := err.(ExceptionError); ok {
						vm.throwException(ee.GetExceptionValue())
						return false, InterpretRuntimeError, Undefined
					}
					var excVal Value
					if errCtor, ok := vm.GetGlobal("Error"); ok {
						if res, callErr := vm.Call(errCtor, Undefined, []Value{NewString(err.Error())}); callErr == nil {
							excVal = res
						} else {
							eo := NewObject(vm.ErrorPrototype).AsPlainObject()
							eo.SetOwn("name", NewString("Error"))
							eo.SetOwn("message", NewString(err.Error()))
							excVal = NewValueFromPlainObject(eo)
						}
					} else {
						eo := NewObject(vm.ErrorPrototype).AsPlainObject()
						eo.SetOwn("name", NewString("Error"))
						eo.SetOwn("message", NewString(err.Error()))
						excVal = NewValueFromPlainObject(eo)
					}
					vm.throwException(excVal)
					return false, InterpretRuntimeError, Undefined
				}
				return true, InterpretOK, *valueToSet
			}
			// No setter: ignored in sloppy code, a TypeError in strict code.
			if vm.IsInStrictMode() {
				vm.ThrowTypeError(fmt.Sprintf("Cannot set property %s of object which has only a getter", symKey.AsSymbol()))
				return false, InterpretRuntimeError, Undefined
			}
			return true, InterpretOK, *valueToSet
		}

		if entry.writable && entry.offset < len(po.properties) {
			po.properties[entry.offset] = *valueToSet
			return true, InterpretOK, *valueToSet
		}
		// Not writable or stale: fall through to slow path
	}

	// Slow path miss
	vm.cacheStats.totalMisses++

	// Accessor own setter path
	if _, s, _, _, ok := po.GetOwnAccessorByKey(NewSymbolKey(symKey)); ok {
		if s.Type() != TypeUndefined {
			_, err := vm.Call(s, *objVal, []Value{*valueToSet})
			if err != nil {
				if ee, ok := err.(ExceptionError); ok {
					vm.throwException(ee.GetExceptionValue())
					return false, InterpretRuntimeError, Undefined
				}
				var excVal Value
				if errCtor, ok := vm.GetGlobal("Error"); ok {
					if res, callErr := vm.Call(errCtor, Undefined, []Value{NewString(err.Error())}); callErr == nil {
						excVal = res
					} else {
						eo := NewObject(vm.ErrorPrototype).AsPlainObject()
						eo.SetOwn("name", NewString("Error"))
						eo.SetOwn("message", NewString(err.Error()))
						excVal = NewValueFromPlainObject(eo)
					}
				} else {
					eo := NewObject(vm.ErrorPrototype).AsPlainObject()
					eo.SetOwn("name", NewString("Error"))
					eo.SetOwn("message", NewString(err.Error()))
					excVal = NewValueFromPlainObject(eo)
				}
				vm.throwException(excVal)
				return false, InterpretRuntimeError, Undefined
			}
			return true, InterpretOK, *valueToSet
		}
		// No setter: ignored in sloppy code, a TypeError in strict code.
		if vm.IsInStrictMode() {
			vm.ThrowTypeError(fmt.Sprintf("Cannot set property %s of object which has only a getter", symKey.AsSymbol()))
			return false, InterpretRuntimeError, Undefined
		}
		return true, InterpretOK, *valueToSet
	}

	// Try to find existing symbol field and update
	updated := false
	for _, f := range po.shape.fields {
		if f.keyKind == KeyKindSymbol && f.symbolVal.obj == symKey.obj {
			if debugVM {
				fmt.Printf("[DBG opSetPropSymbol] Updating existing symbol property on obj=%p, symbol=%s, offset=%d, writable=%v, value=%s\n", po, symKey.AsSymbol(), f.offset, f.writable, valueToSet.Inspect())
			}
			if !f.writable && vm.IsInStrictMode() {
				vm.ThrowTypeError(fmt.Sprintf("Cannot assign to read only property '%s' of object", symKey.AsSymbol()))
				return false, InterpretRuntimeError, Undefined
			}
			if f.writable && f.offset < len(po.properties) {
				po.properties[f.offset] = *valueToSet
			}
			// Update cache with flags
			cache.updateCache(po.shape, symPropName, f.offset, f.isAccessor, f.writable)
			updated = true
			break
		}
	}
	if updated {
		return true, InterpretOK, *valueToSet
	}

	// Define new data property by symbol key with default assignment semantics:
	// writable=true, enumerable=true, configurable=true (per ECMAScript [[Set]])
	if debugVM {
		fmt.Printf("[DBG opSetPropSymbol] Defining new symbol property on obj=%p, symbol=%s, value=%s\n", po, symKey.AsSymbol(), valueToSet.Inspect())
	}
	// OrdinarySet → CreateDataProperty fails on a non-extensible object.
	if !po.IsExtensible() {
		if vm.IsInStrictMode() {
			vm.ThrowTypeError(fmt.Sprintf("Cannot add property %s, object is not extensible", symKey.AsSymbol()))
			return false, InterpretRuntimeError, Undefined
		}
		return true, InterpretOK, *valueToSet
	}
	w, e, c := true, true, true
	po.DefineOwnPropertyByKey(NewSymbolKey(symKey), *valueToSet, &w, &e, &c)
	// Find new field to cache
	for _, f := range po.shape.fields {
		if f.keyKind == KeyKindSymbol && f.symbolVal.obj == symKey.obj {
			cache.updateCache(po.shape, symPropName, f.offset, f.isAccessor, f.writable)
			break
		}
	}
	return true, InterpretOK, *valueToSet
}

// arraySetNamed is OrdinarySet (ECMA-262 10.1.9.2) for a string key on an
// Array exotic object, as reached by `arr.name = v`: "length" goes through
// ArraySetLength, an own accessor calls its setter, an own non-writable
// property or a non-extensible array rejects the write (TypeError in strict
// code, silently ignored otherwise), and an inherited setter wins over
// creating a new own property.
func (vm *VM) arraySetNamed(arr *ArrayObject, objVal *Value, propName string, valueToSet *Value) (bool, InterpretResult, Value) {
	reject := func(msg string) (bool, InterpretResult, Value) {
		if vm.IsInStrictMode() {
			if excErr, ok := vm.NewTypeError(msg).(ExceptionError); ok {
				vm.throwException(excErr.GetExceptionValue())
				return false, InterpretRuntimeError, Undefined
			}
		}
		return true, InterpretOK, *valueToSet
	}
	if propName == "length" {
		// ArraySetLength steps 3-5 (toPrimitive handles a Number wrapper).
		primValue := vm.toPrimitive(*valueToSet, "number")
		if vm.unwinding {
			return false, InterpretRuntimeError, Undefined
		}
		newLenFloat := primValue.ToFloat()
		newLen := uint32(newLenFloat)
		if newLenFloat != float64(newLen) || newLenFloat < 0 {
			if excErr, ok := vm.NewRangeError("Invalid array length").(ExceptionError); ok {
				vm.throwException(excErr.GetExceptionValue())
				return false, InterpretRuntimeError, Undefined
			}
		}
		if !arr.ArraySetLength(true, int(newLen), nil, nil, nil, false) {
			return reject("Cannot assign to read only property 'length' of object '[object Array]'")
		}
		return true, InterpretOK, *valueToSet
	}
	if arr.HasAccessors() {
		if _, setter, _, _, ok := arr.GetOwnAccessor(propName); ok {
			if setter.Type() == TypeUndefined {
				return reject(fmt.Sprintf("Cannot set property %s of [object Array] which has only a getter", propName))
			}
			if _, err := vm.Call(setter, *objVal, []Value{*valueToSet}); err != nil {
				if ee, ok := err.(ExceptionError); ok {
					vm.throwException(ee.GetExceptionValue())
					return false, InterpretRuntimeError, Undefined
				}
				vm.ThrowTypeError(err.Error())
				return false, InterpretRuntimeError, Undefined
			}
			return true, InterpretOK, *valueToSet
		}
	}
	if idx, isIndex := tryParseArrayIndex(propName); isIndex {
		if !arr.HasOwnIndexProperty(propName, idx) {
			if handled, err := vm.ArrayPrototypeSetterFor(*objVal, idx, *valueToSet); err != nil {
				if ee, ok := err.(ExceptionError); ok {
					vm.throwException(ee.GetExceptionValue())
				}
				return false, InterpretRuntimeError, Undefined
			} else if handled {
				return true, InterpretOK, *valueToSet
			}
		}
		if !arr.CanSetIndex(idx) {
			return reject(fmt.Sprintf("Cannot assign to read only property '%s' of object '[object Array]'", propName))
		}
		arr.Set(idx, *valueToSet)
		return true, InterpretOK, *valueToSet
	}
	if _, desc, exists := arr.GetOwnPropertyDescriptor(propName); exists {
		if !desc.Writable || arr.frozen {
			return reject(fmt.Sprintf("Cannot assign to read only property '%s' of object '[object Array]'", propName))
		}
		arr.SetOwn(propName, *valueToSet)
		return true, InterpretOK, *valueToSet
	}
	if handled, ok, status, val := vm.checkCustomProtoChainAccessorSetter(vm.arrayProto(arr), propName, objVal, valueToSet); handled {
		return ok, status, val
	}
	if !arr.IsExtensible() {
		return reject(fmt.Sprintf("Cannot add property %s, object is not extensible", propName))
	}
	arr.SetOwn(propName, *valueToSet)
	return true, InterpretOK, *valueToSet
}

// ProxySetHook is the Proxy [[Set]](P, V, Receiver), installed by the
// builtins package (which owns the trap logic) so ordinary [[Set]] can hand
// over to a Proxy found on a plain object's prototype chain.
var ProxySetHook func(vm *VM, proxy Value, propName string, value Value, receiver Value) (bool, error)

// CallableDeleteHook is [[Delete]] of a symbol-keyed property on a function
// value (whose own properties live in side tables), installed by the
// builtins package next to Reflect.deleteProperty. It returns false when the
// property exists and is non-configurable.
var CallableDeleteHook func(target Value, key Value) bool

// ProxyGetOwnPropertyHook is the Proxy [[GetOwnProperty]](P), installed by the
// builtins package. It gives the property's descriptor object, or undefined.
var ProxyGetOwnPropertyHook func(vm *VM, proxy *ProxyObject, key Value) (Value, error)
