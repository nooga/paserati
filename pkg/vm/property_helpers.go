package vm

import (
	"strconv"
	"unsafe"
)

// handleCallableProperty handles property access on functions and closures
// This consolidates the duplicate logic for these callable types
func (vm *VM) handleCallableProperty(objVal Value, propName string) (Value, bool) {
	var fn *FunctionObject
	var closure *ClosureObject

	switch objVal.Type() {
	case TypeFunction:
		fn = AsFunction(objVal)
	case TypeClosure:
		closure = AsClosure(objVal)
		fn = closure.Fn
	case TypeBoundFunction, TypeNativeFunction, TypeNativeFunctionWithProps, TypeAsyncNativeFunction:
		// Bound/native/async functions inherit from Function.prototype but don't have FunctionObject
		fn = nil
	default:
		return Undefined, false
	}

	// For closures, check closure's own Properties first (for .prototype and other per-instance props)
	if closure != nil && closure.Properties != nil {
		// Check for accessor properties first (getters/setters)
		if getter, _, _, _, exists := closure.Properties.GetOwnAccessor(propName); exists {
			if getter.Type() != TypeUndefined {
				res, err := vm.Call(getter, objVal, nil)
				if err != nil {
					if ee, ok := err.(ExceptionError); ok {
						vm.throwException(ee.GetExceptionValue())
					} else {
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
					}
					return Undefined, false
				}
				return res, true
			}
			return Undefined, true
		}
		// Check for regular data properties
		if prop, exists := closure.Properties.GetOwn(propName); exists {
			return prop, true
		}
	}

	// For bound functions, check their Properties for user-defined properties
	if objVal.Type() == TypeBoundFunction {
		bf := objVal.AsBoundFunction()
		if bf.Properties != nil {
			// Check for accessor properties first (getters/setters)
			if getter, _, _, _, exists := bf.Properties.GetOwnAccessor(propName); exists {
				if getter.Type() != TypeUndefined {
					res, err := vm.Call(getter, objVal, nil)
					if err != nil {
						if ee, ok := err.(ExceptionError); ok {
							vm.throwException(ee.GetExceptionValue())
						} else {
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
						}
						return Undefined, false
					}
					return res, true
				}
				return Undefined, true
			}
			// Check for regular data properties
			if prop, exists := bf.Properties.GetOwn(propName); exists {
				return prop, true
			}
		}
	}

	// Special handling for "prototype" property (not available on bound functions)
	if fn != nil && propName == "prototype" {
		if closure != nil {
			// For closures, use GetPrototypeWithVM which checks closure.Properties first
			result := closure.GetPrototypeWithVM(vm)
			return result, true
		}
		// For TypeFunction (not closure), use fn.GetOrCreatePrototypeWithVM
		result := fn.GetOrCreatePrototypeWithVM(vm)
		return result, true
	}

	// Other function properties (if any) - not available on bound functions
	// Check these BEFORE the strict mode caller/arguments restriction, because
	// classes can have getters/methods named "arguments" or "caller" that should work
	if fn != nil && fn.Properties != nil {
		// Check for accessor properties first (getters/setters)
		if getter, _, _, _, exists := fn.Properties.GetOwnAccessor(propName); exists {
			if getter.Type() != TypeUndefined {
				// Call the getter with the function object as 'this'
				res, err := vm.Call(getter, objVal, nil)
				if err != nil {
					// If the getter throws, we need to propagate the exception
					if ee, ok := err.(ExceptionError); ok {
						vm.throwException(ee.GetExceptionValue())
					} else {
						// Wrap non-exception error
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
					}
					// Return undefined; the exception is already set
					return Undefined, false
				}
				return res, true
			}
			// Getter is undefined - return undefined
			return Undefined, true
		}
		// Check for regular data properties
		if prop, exists := fn.Properties.GetOwn(propName); exists {
			return prop, true
		}
	}

	// "caller" and "arguments" restricted property handling:
	// - Strict mode functions, arrow functions, generators, async functions:
	//   fall through to Function.prototype's throwing accessor properties (per ECMAScript spec).
	// - Non-strict regular function declarations/expressions:
	//   return undefined as an own-property-like shadow (sloppy mode allows access).
	if propName == "caller" || propName == "arguments" {
		if fn != nil && !fn.IsArrowFunction && !fn.IsGenerator && !fn.IsAsync {
			isStrict := fn.Chunk != nil && fn.Chunk.IsStrict
			if !isStrict {
				// Sloppy mode regular function: return undefined (we don't track caller/arguments)
				return Undefined, true
			}
		}
		// Strict functions, arrow functions, generators, async functions, bound/native functions:
		// fall through to prototype chain lookup which finds the throwing accessor.
	}

	// Expose intrinsic function properties like .name
	// Check DeletedName flag for bytecode functions/closures
	if propName == "name" {
		switch objVal.Type() {
		case TypeFunction:
			fn := objVal.AsFunction()
			if fn.DeletedName {
				// Fall through to prototype lookup below
				break
			}
			return NewString(fn.Name), true
		case TypeClosure:
			fn := objVal.AsClosure().Fn
			if fn.DeletedName {
				// Fall through to prototype lookup below
				break
			}
			return NewString(fn.Name), true
		case TypeNativeFunction:
			nf := objVal.AsNativeFunction()
			if nf.DeletedName {
				break
			}
			return NewString(nf.Name), true
		case TypeAsyncNativeFunction:
			return NewString(objVal.AsAsyncNativeFunction().Name), true
		case TypeNativeFunctionWithProps:
			nfp := objVal.AsNativeFunctionWithProps()
			if nfp.DeletedName {
				break
			}
			return NewString(nfp.Name), true
		case TypeBoundFunction:
			// Bound functions: "name" is a real own property set at bind time.
			// If it was deleted (configurable:true), fall through to prototype lookup.
			bf := objVal.AsBoundFunction()
			if bf.Properties != nil {
				if v, ok := bf.Properties.GetOwn("name"); ok {
					return v, true
				}
			}
			// Deleted — fall through
		}
	}

	// Expose intrinsic function properties like .length
	// Per ECMAScript spec, length is the number of parameters before the first default parameter
	// Check DeletedLength flag for bytecode functions/closures
	if propName == "length" {
		switch objVal.Type() {
		case TypeFunction:
			fn := objVal.AsFunction()
			if fn.DeletedLength {
				// Fall through to prototype lookup below
				break
			}
			return NumberValue(float64(fn.Length)), true
		case TypeClosure:
			fn := objVal.AsClosure().Fn
			if fn.DeletedLength {
				// Fall through to prototype lookup below
				break
			}
			return NumberValue(float64(fn.Length)), true
		case TypeNativeFunction:
			nf := objVal.AsNativeFunction()
			if nf.DeletedLength {
				break
			}
			return NumberValue(float64(nf.Arity)), true
		case TypeAsyncNativeFunction:
			return NumberValue(float64(objVal.AsAsyncNativeFunction().Arity)), true
		case TypeNativeFunctionWithProps:
			nfp := objVal.AsNativeFunctionWithProps()
			if nfp.DeletedLength {
				break
			}
			return NumberValue(float64(nfp.Arity)), true
		case TypeBoundFunction:
			// Bound functions: "length" is a real own property set at bind time.
			// If it was deleted (configurable:true), fall through to prototype lookup.
			bf := objVal.AsBoundFunction()
			if bf.Properties != nil {
				if v, ok := bf.Properties.GetOwn("length"); ok {
					return v, true
				}
			}
			// Deleted — fall through
		}
	}

	// Walk the closure's [[Prototype]] chain for inherited static properties (class inheritance).
	// This runs only after every own property (Properties, intrinsic name and
	// length) has missed: an own property always shadows an inherited one, so a
	// subclass keeps its own name/length even when its parent redefined them.
	// This handles `class C extends B { }` where C.staticMethod should find B.staticMethod
	// Only walk user-defined class constructors (Closure/Function), stop at built-in prototypes
	// NOTE: never resolve "prototype" itself here. closure.GetProto() is the function's
	// internal [[Prototype]] slot (e.g. GeneratorFunction.prototype for `function*(){}`), which
	// is a distinct concept from the function's own visible `.prototype` property. Generator
	// functions' [[Prototype]] carries an own "prototype" property pointing at the *shared*
	// GeneratorPrototype singleton — matching on it here would hand out that shared object
	// instead of lazily creating a fresh per-instance prototype below.
	// A built-in constructor with an explicit [[Prototype]] (Uint8Array's is
	// %TypedArray%) inherits its statics (from, of) the same way.
	inheritFrom := Undefined
	if closure != nil {
		inheritFrom = closure.GetProto()
	} else if objVal.Type() == TypeNativeFunctionWithProps {
		if p := vm.prototypeOf(objVal); p != vm.FunctionPrototype && p != objVal {
			inheritFrom = p
		}
	}
	if propName != "prototype" && inheritFrom.Type() != TypeNull && inheritFrom.Type() != TypeUndefined {
		proto := inheritFrom
		for proto.Type() != TypeNull && proto.Type() != TypeUndefined {
			switch proto.Type() {
			case TypeClosure:
				cl := proto.AsClosure()
				if cl.Properties != nil {
					// Check accessor properties (getters/setters) before plain data
					// properties — e.g. chalk's `level` getter defined via
					// Object.defineProperty on a Function-typed prototype.
					if getter, _, _, _, exists := cl.Properties.GetOwnAccessor(propName); exists {
						if getter.Type() != TypeUndefined {
							res, err := vm.Call(getter, objVal, nil)
							if err != nil {
								if ee, ok := err.(ExceptionError); ok {
									vm.throwException(ee.GetExceptionValue())
								} else {
									vm.throwException(NewString(err.Error()))
								}
								return Undefined, false
							}
							return res, true
						}
						return Undefined, true
					}
					if prop, exists := cl.Properties.GetOwn(propName); exists {
						return prop, true
					}
				}
				proto = cl.GetProto()
			case TypeFunction:
				fn := proto.AsFunction()
				if fn.Properties != nil {
					// Check accessor properties (getters/setters) before plain data
					// properties — see TypeClosure case above for rationale.
					if getter, _, _, _, exists := fn.Properties.GetOwnAccessor(propName); exists {
						if getter.Type() != TypeUndefined {
							res, err := vm.Call(getter, objVal, nil)
							if err != nil {
								if ee, ok := err.(ExceptionError); ok {
									vm.throwException(ee.GetExceptionValue())
								} else {
									vm.throwException(NewString(err.Error()))
								}
								return Undefined, false
							}
							return res, true
						}
						return Undefined, true
					}
					if prop, exists := fn.Properties.GetOwn(propName); exists {
						return prop, true
					}
				}
				proto = fn.Prototype
			case TypeObject:
				// Object.setPrototypeOf(fn, plainObject) — e.g. chalk's createChalk.prototype
				po := proto.AsPlainObject()
				if po == nil {
					proto = Null
					break
				}
				if getter, _, _, _, exists := po.GetOwnAccessor(propName); exists {
					if getter.Type() != TypeUndefined {
						res, err := vm.Call(getter, objVal, nil)
						if err != nil {
							if ee, ok := err.(ExceptionError); ok {
								vm.throwException(ee.GetExceptionValue())
							} else {
								vm.throwException(NewString(err.Error()))
							}
							return Undefined, false
						}
						return res, true
					}
					return Undefined, true
				}
				if prop, exists := po.GetOwn(propName); exists {
					return prop, true
				}
				proto = po.GetPrototype()
			case TypeNativeFunctionWithProps, TypeNativeFunction:
				// `caller` and `arguments` are modelled only as
				// Function.prototype's %ThrowTypeError% poison-pill accessors
				// here; ordinary non-strict functions carry no own legacy
				// versions to shadow them. Reaching the pill through this new
				// link would turn every legacy `f.caller` read into a throw,
				// where both this VM (undefined) and V8 (null) answer with a
				// value - so leave those two to the handling further down.
				if propName == "caller" || propName == "arguments" {
					proto = Null
					break
				}
				// A built-in constructor standing in the chain, i.e.
				// `class P extends Promise {}`. This used to hit the default
				// below and stop dead, so a class extending a native
				// constructor inherited none of its statics - Promise.resolve,
				// Uint8Array.from, Map.groupBy and friends were all undefined
				// on the subclass. Function.prototype is itself one of these
				// and is reached the same way, which is what the old comment
				// meant by "handled by the FunctionPrototype lookup below";
				// finding call/apply/bind here instead gives the same answer.
				props := OwnPropertiesTable(proto)
				if props == nil {
					proto = Null
					break
				}
				if getter, _, _, _, exists := props.GetOwnAccessor(propName); exists {
					if getter.Type() != TypeUndefined {
						res, err := vm.Call(getter, objVal, nil)
						if err != nil {
							if ee, ok := err.(ExceptionError); ok {
								vm.throwException(ee.GetExceptionValue())
							} else {
								vm.throwException(NewString(err.Error()))
							}
							return Undefined, false
						}
						return res, true
					}
					return Undefined, true
				}
				if prop, exists := props.GetOwn(propName); exists {
					return prop, true
				}
				proto = props.GetPrototype()
			default:
				// Any other kind can't carry static properties in this VM's
				// model; stop rather than spin.
				proto = Null
			}
		}
	}

	// Expose .constructor on functions to return the appropriate constructor
	if propName == "constructor" {
		// For async functions, return the AsyncFunction constructor
		// For regular functions, return the Function constructor
		if fn != nil && fn.IsAsync && !fn.IsGenerator {
			// AsyncFunction constructor (not a global, but stored in VM)
			if vm.AsyncFunctionConstructor.IsCallable() {
				return vm.AsyncFunctionConstructor, true
			}
		}
		// In JS, Function.prototype.constructor === Function
		// For callable values, return global Function constructor if available
		// Lookup global 'Function' constructor via VM API
		if ctorVal, ok := vm.GetGlobal("Function"); ok && ctorVal.IsCallable() {
			return ctorVal, true
		}
		// Fallback: undefined
		return Undefined, true
	}

	// Expose __proto__ on functions to return Function.prototype
	// This allows Function.prototype.isPrototypeOf(Boolean) to work correctly
	// Special case: Function.prototype itself has Object.prototype as its __proto__
	if propName == "__proto__" {
		if objVal.Is(vm.FunctionPrototype) {
			return vm.ObjectPrototype, true
		}
		return vm.FunctionPrototype, true
	}

	// Check function prototype methods using the VM's FunctionPrototype
	// and walk the prototype chain (Function.prototype -> Object.prototype)
	// For cross-realm functions, use their home realm's FunctionPrototype
	funcPrototype := vm.FunctionPrototype
	if fn != nil && fn.HomeRealm != nil && fn.HomeRealm != vm.currentRealm {
		funcPrototype = fn.HomeRealm.FunctionPrototype
	}
	if funcPrototype.Type() == TypeObject {
		funcProto := funcPrototype.AsPlainObject()
		if method, exists := funcProto.GetOwn(propName); exists {
			UpdatePrototypeStats("function_proto", 1)
			// Always return the raw method. The VM's OpCallMethod path binds 'this' correctly.
			return method, true
		}
		// Walk prototype chain to Object.prototype
		proto := funcProto.GetPrototype()
		for proto.Type() != TypeNull && proto.Type() != TypeUndefined {
			if proto.Type() == TypeObject {
				if method, exists := proto.AsPlainObject().GetOwn(propName); exists {
					UpdatePrototypeStats("object_proto_via_function", 1)
					return method, true
				}
				proto = proto.AsPlainObject().GetPrototype()
			} else {
				break
			}
		}
	} else if funcPrototype.Type() == TypeNativeFunctionWithProps {
		// Function.prototype is a callable NativeFunctionWithProps
		funcProtoObj := funcPrototype.AsNativeFunctionWithProps()
		// Check for accessor properties first (e.g., caller, arguments throwing accessors)
		if getter, _, _, _, exists := funcProtoObj.Properties.GetOwnAccessor(propName); exists {
			if getter.Type() != TypeUndefined {
				res, err := vm.Call(getter, objVal, nil)
				if err != nil {
					if ee, ok := err.(ExceptionError); ok {
						vm.throwException(ee.GetExceptionValue())
					} else {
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
					}
					return Undefined, false
				}
				return res, true
			}
			return Undefined, true
		}
		if method, exists := funcProtoObj.Properties.GetOwn(propName); exists {
			UpdatePrototypeStats("function_proto", 1)
			return method, true
		}
		// Function.prototype's own "length" and "name" are intrinsic (not in
		// its table): a function whose own one was deleted inherits them.
		if (propName == "length" || propName == "name") && !objVal.Is(funcPrototype) {
			if v, ok := vm.handleCallableProperty(funcPrototype, propName); ok {
				return v, true
			}
		}
		// Walk prototype chain to Object.prototype
		proto := funcProtoObj.Properties.GetPrototype()
		for proto.Type() != TypeNull && proto.Type() != TypeUndefined {
			if proto.Type() == TypeObject {
				if method, exists := proto.AsPlainObject().GetOwn(propName); exists {
					UpdatePrototypeStats("object_proto_via_function", 1)
					return method, true
				}
				proto = proto.AsPlainObject().GetPrototype()
			} else {
				break
			}
		}
	}

	return Undefined, true // Property doesn't exist, but lookup succeeded
}

// checkFunctionProtoAccessorSetter checks if Function.prototype has an accessor property
// with a setter for the given name. If so, invokes the setter. This implements the
// ECMAScript [[Set]] semantics where prototype accessor setters are invoked even when
// the receiver doesn't have an own property (e.g., Function.prototype.caller setter).
// Returns (handled, ok, status, value) where handled=true means an accessor was found.
// ok/status/value follow opSetProp return conventions.
func (vm *VM) checkFunctionProtoAccessorSetter(propName string, objVal *Value, valueToSet *Value) (bool, bool, InterpretResult, Value) {
	if vm.FunctionPrototype.Type() == TypeNativeFunctionWithProps {
		funcProtoObj := vm.FunctionPrototype.AsNativeFunctionWithProps()
		if _, setter, _, _, ok := funcProtoObj.Properties.GetOwnAccessor(propName); ok && setter.Type() != TypeUndefined {
			_, err := vm.Call(setter, *objVal, []Value{*valueToSet})
			if err != nil {
				if ee, ok := err.(ExceptionError); ok {
					vm.throwException(ee.GetExceptionValue())
				} else {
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
				}
				if !vm.unwinding {
					return true, false, InterpretOK, Undefined
				}
				return true, false, InterpretRuntimeError, Undefined
			}
			return true, true, InterpretOK, *valueToSet
		}
	}
	return false, false, InterpretOK, Undefined
}

// checkCustomProtoChainAccessorSetter walks a Closure/Function's *custom*
// [[Prototype]] chain (set via Object.setPrototypeOf, e.g. chalk's
// `Object.setPrototypeOf(builder, proto)` where proto is itself a Function)
// looking for an inherited accessor property with a setter. This mirrors the
// getter-side walk in handleCallableProperty: without it, `fn.level = v` where
// `level` is a setter defined on a Function-typed prototype silently creates
// a shadowing own data property on fn instead of invoking the inherited
// setter, matching the getter bug's root cause (issue #223).
func (vm *VM) checkCustomProtoChainAccessorSetter(startProto Value, propName string, objVal *Value, valueToSet *Value) (handled bool, ok bool, status InterpretResult, val Value) {
	proto := startProto
	for proto.Type() != TypeNull && proto.Type() != TypeUndefined {
		switch proto.Type() {
		case TypeClosure:
			cl := proto.AsClosure()
			if cl.Properties != nil {
				if _, setter, _, _, exists := cl.Properties.GetOwnAccessor(propName); exists {
					if setter.Type() == TypeUndefined {
						// Accessor exists but has no setter: per spec this is a
						// silent no-op in sloppy mode (throwing is handled by
						// the caller's strict-mode logic elsewhere, if any).
						return true, true, InterpretOK, *valueToSet
					}
					_, err := vm.Call(setter, *objVal, []Value{*valueToSet})
					if err != nil {
						if ee, ok := err.(ExceptionError); ok {
							vm.throwException(ee.GetExceptionValue())
						} else {
							vm.throwException(NewString(err.Error()))
						}
						return true, false, InterpretRuntimeError, Undefined
					}
					return true, true, InterpretOK, *valueToSet
				}
				if _, exists := cl.Properties.GetOwn(propName); exists {
					// Inherited plain data property: per spec, assignment
					// creates a new own property on the receiver rather than
					// mutating the inherited one, so stop walking and let the
					// caller fall through to its normal own-property set path.
					return false, false, InterpretOK, Undefined
				}
			}
			proto = cl.GetProto()
		case TypeFunction:
			fnProto := proto.AsFunction()
			if fnProto.Properties != nil {
				if _, setter, _, _, exists := fnProto.Properties.GetOwnAccessor(propName); exists {
					if setter.Type() == TypeUndefined {
						return true, true, InterpretOK, *valueToSet
					}
					_, err := vm.Call(setter, *objVal, []Value{*valueToSet})
					if err != nil {
						if ee, ok := err.(ExceptionError); ok {
							vm.throwException(ee.GetExceptionValue())
						} else {
							vm.throwException(NewString(err.Error()))
						}
						return true, false, InterpretRuntimeError, Undefined
					}
					return true, true, InterpretOK, *valueToSet
				}
				if _, exists := fnProto.Properties.GetOwn(propName); exists {
					return false, false, InterpretOK, Undefined
				}
			}
			proto = fnProto.Prototype
		case TypeObject:
			po := proto.AsPlainObject()
			if po == nil {
				return false, false, InterpretOK, Undefined
			}
			if _, setter, _, _, exists := po.GetOwnAccessor(propName); exists {
				if setter.Type() == TypeUndefined {
					return true, true, InterpretOK, *valueToSet
				}
				_, err := vm.Call(setter, *objVal, []Value{*valueToSet})
				if err != nil {
					if ee, ok := err.(ExceptionError); ok {
						vm.throwException(ee.GetExceptionValue())
					} else {
						vm.throwException(NewString(err.Error()))
					}
					return true, false, InterpretRuntimeError, Undefined
				}
				return true, true, InterpretOK, *valueToSet
			}
			if _, exists := po.GetOwn(propName); exists {
				return false, false, InterpretOK, Undefined
			}
			proto = po.GetPrototype()
		default:
			return false, false, InterpretOK, Undefined
		}
	}
	return false, false, InterpretOK, Undefined
}

// handlePrimitiveMethod handles prototype method lookup for primitive types
func (vm *VM) handlePrimitiveMethod(objVal Value, propName string) (Value, bool) {
	// Handle undefined/null objects
	if objVal.Type() == TypeUndefined || objVal.Type() == TypeNull {
		return Undefined, false
	}

	var prototype *PlainObject

	switch objVal.Type() {
	case TypeString:
		prototype = vm.StringPrototype.AsPlainObject()
	case TypeFloatNumber, TypeIntegerNumber:
		if vm.NumberPrototype.Type() == TypeObject {
			prototype = vm.NumberPrototype.AsPlainObject()
		}
	case TypeBoolean:
		// Auto-box primitive boolean to access Boolean.prototype methods
		if vm.BooleanPrototype.Type() == TypeObject {
			prototype = vm.BooleanPrototype.AsPlainObject()
		}
	case TypeArray:
		// Subclass instances (`class S extends Array {}`) carry a per-instance
		// prototype whose chain runs S.prototype -> Array.prototype, so a method
		// override on the subclass resolves before the intrinsic builtin. Normal
		// arrays leave it unset and fall back to the realm's Array.prototype.
		// An explicit Object.setPrototypeOf(arr, null) (#418) must leave
		// `prototype` nil rather than fall to the intrinsic below it -
		// TypeNull is a real, deliberately-stored override (see subclass.go's
		// InstancePrototypeOverride), not "unset".
		// An own property - an index accessor or element - shadows anything
		// inherited; opGetProp's array step reads it.
		if arr := objVal.AsArray(); arr != nil {
			if arr.HasAccessors() {
				if _, _, _, _, ok := arr.GetOwnAccessor(propName); ok {
					return Undefined, false
				}
			}
			if idx, ok := tryParseArrayIndex(propName); ok && ArrayHasOwnIndex(arr, idx) {
				return Undefined, false
			}
		}
		if arr := objVal.AsArray(); arr != nil && arr.prototype.Type() == TypeObject {
			prototype = arr.prototype.AsPlainObject()
		} else if arr == nil || arr.prototype.Type() != TypeNull {
			prototype = vm.ArrayPrototype.AsPlainObject()
		}
	case TypeMap:
		if mp := objVal.AsMap(); mp != nil && mp.prototype.Type() == TypeObject {
			prototype = mp.prototype.AsPlainObject()
		} else if mp == nil || mp.prototype.Type() != TypeNull {
			if vm.MapPrototype.Type() == TypeObject {
				prototype = vm.MapPrototype.AsPlainObject()
			}
		}
	case TypeSet:
		if st := objVal.AsSet(); st != nil && st.prototype.Type() == TypeObject {
			prototype = st.prototype.AsPlainObject()
		} else if st == nil || st.prototype.Type() != TypeNull {
			if vm.SetPrototype.Type() == TypeObject {
				prototype = vm.SetPrototype.AsPlainObject()
			}
		}
	case TypeRegExp:
		// Same per-instance override handling as TypeArray/TypeMap/TypeSet/
		// TypePromise above (subclassing, or an explicit
		// Object.setPrototypeOf - #418): this case used to ignore any
		// override entirely and always resolve through the intrinsic
		// RegExp.prototype, which both silently defeated `class S extends
		// RegExp {}` method overrides and, worse, kept resolving methods
		// like `.test` through the intrinsic even after
		// Object.setPrototypeOf(re, null) - disagreeing with
		// Object.getPrototypeOf(re), which correctly reported null.
		if re := objVal.AsRegExpObject(); re != nil && re.GetPrototype().Type() == TypeObject {
			prototype = re.GetPrototype().AsPlainObject()
		} else if re == nil || re.GetPrototype().Type() != TypeNull {
			if vm.RegExpPrototype.Type() == TypeObject {
				prototype = vm.RegExpPrototype.AsPlainObject()
			}
		}
	case TypeSymbol:
		if vm.SymbolPrototype.Type() == TypeObject {
			prototype = vm.SymbolPrototype.AsPlainObject()
		}
	case TypeBigInt:
		if vm.BigIntPrototype.Type() == TypeObject {
			prototype = vm.BigIntPrototype.AsPlainObject()
		}
	// TypeGenerator/TypeAsyncGenerator are deliberately NOT handled here
	// (unlike every other exotic kind above): their per-instance Prototype
	// field can hold any object-kind Value or an explicit Null override
	// since #418, which this function's *PlainObject-typed `prototype` local
	// can't represent. opGetProp's own dedicated Generator/AsyncGenerator
	// blocks (which run right after this function returns unhandled) use
	// finishProtoChainGet instead, which walks correctly regardless of what
	// kind of value is in the chain - see those blocks for the real logic.
	case TypePromise:
		if pr := objVal.AsPromise(); pr != nil && pr.prototype.Type() == TypeObject {
			// Per-instance [[Prototype]] override set by a subclass ctor
			// (`class S extends Promise {}`) takes precedence, so an
			// overridden method like `then` resolves to the subclass's
			// before falling back to the intrinsic - see paserati#198.
			prototype = pr.prototype.AsPlainObject()
		} else if pr == nil || pr.prototype.Type() != TypeNull {
			// An explicit Object.setPrototypeOf(promise, null) (#418) must
			// leave `prototype` nil, not fall back to the intrinsic.
			if vm.PromisePrototype.Type() == TypeObject {
				prototype = vm.PromisePrototype.AsPlainObject()
			}
		}
	case TypeTypedArray:
		// Get the appropriate typed array prototype based on element type
		ta := objVal.AsTypedArray()
		if ta != nil {
			// A canonical numeric key is an integer-indexed element read
			// (10.4.5.4): the element when the index is valid, otherwise
			// undefined - never the prototype chain. String and BigInt keys
			// (`ta["1"]`, `ta[1n]`) reach here from OpGetIndex; without this
			// they fell through to the prototype and read undefined
			// (paserati#587). Same test as the `in` operator's case.
			if propName == "-0" {
				return Undefined, true
			}
			if f, err := strconv.ParseFloat(propName, 64); err == nil && NumberValue(f).ToString() == propName {
				if f >= 0 && f == float64(int(f)) && int(f) < ta.GetLength() {
					return ta.GetElement(int(f)), true
				}
				return Undefined, true
			}
			// Check own properties first (e.g., overridden constructor)
			if val, ok := ta.GetOwnProperty(propName); ok {
				return val, true
			}
			// A per-instance [[Prototype]] override (subclassing a native
			// TypedArray constructor, or a custom newTarget.prototype via
			// Reflect.construct/GetPrototypeFromConstructor) takes precedence
			// over the intrinsic default resolved below.
			if ta.GetPrototype().Type() == TypeObject {
				prototype = ta.GetPrototype().AsPlainObject()
				break
			}
			// An explicit Object.setPrototypeOf(typedArray, null) (#418)
			// must leave `prototype` nil (no prototype at all) rather than
			// fall through to the intrinsic %TypedArray%.prototype resolved
			// below - TypeNull is a deliberately-stored override, not "unset".
			if ta.GetPrototype().Type() == TypeNull {
				break
			}
			// Resolve prototype dynamically via global constructors to avoid missing VM fields
			switch ta.GetElementType() {
			case TypedArrayUint8:
				if ctor, ok := vm.GetGlobal("Uint8Array"); ok {
					if ctor.Type() == TypeNativeFunctionWithProps {
						fn := ctor.AsNativeFunctionWithProps()
						if p, hit := fn.Properties.GetOwn("prototype"); hit {
							prototype = p.AsPlainObject()
						}
					}
				}
			case TypedArrayUint8Clamped:
				if ctor, ok := vm.GetGlobal("Uint8ClampedArray"); ok {
					if ctor.Type() == TypeNativeFunctionWithProps {
						fn := ctor.AsNativeFunctionWithProps()
						if p, hit := fn.Properties.GetOwn("prototype"); hit {
							prototype = p.AsPlainObject()
						}
					}
				}
			case TypedArrayInt8:
				if ctor, ok := vm.GetGlobal("Int8Array"); ok {
					if ctor.Type() == TypeNativeFunctionWithProps {
						fn := ctor.AsNativeFunctionWithProps()
						if p, hit := fn.Properties.GetOwn("prototype"); hit {
							prototype = p.AsPlainObject()
						}
					}
				}
			case TypedArrayInt16:
				if ctor, ok := vm.GetGlobal("Int16Array"); ok {
					if ctor.Type() == TypeNativeFunctionWithProps {
						fn := ctor.AsNativeFunctionWithProps()
						if p, hit := fn.Properties.GetOwn("prototype"); hit {
							prototype = p.AsPlainObject()
						}
					}
				}
			case TypedArrayUint16:
				if ctor, ok := vm.GetGlobal("Uint16Array"); ok {
					if ctor.Type() == TypeNativeFunctionWithProps {
						fn := ctor.AsNativeFunctionWithProps()
						if p, hit := fn.Properties.GetOwn("prototype"); hit {
							prototype = p.AsPlainObject()
						}
					}
				}
			case TypedArrayUint32:
				if ctor, ok := vm.GetGlobal("Uint32Array"); ok {
					if ctor.Type() == TypeNativeFunctionWithProps {
						fn := ctor.AsNativeFunctionWithProps()
						if p, hit := fn.Properties.GetOwn("prototype"); hit {
							prototype = p.AsPlainObject()
						}
					}
				}
			case TypedArrayInt32:
				if ctor, ok := vm.GetGlobal("Int32Array"); ok {
					if ctor.Type() == TypeNativeFunctionWithProps {
						fn := ctor.AsNativeFunctionWithProps()
						if p, hit := fn.Properties.GetOwn("prototype"); hit {
							prototype = p.AsPlainObject()
						}
					}
				}
			case TypedArrayFloat16:
				if ctor, ok := vm.GetGlobal("Float16Array"); ok {
					if ctor.Type() == TypeNativeFunctionWithProps {
						fn := ctor.AsNativeFunctionWithProps()
						if p, hit := fn.Properties.GetOwn("prototype"); hit {
							prototype = p.AsPlainObject()
						}
					}
				}
			case TypedArrayFloat32:
				if ctor, ok := vm.GetGlobal("Float32Array"); ok {
					if ctor.Type() == TypeNativeFunctionWithProps {
						fn := ctor.AsNativeFunctionWithProps()
						if p, hit := fn.Properties.GetOwn("prototype"); hit {
							prototype = p.AsPlainObject()
						}
					}
				}
			case TypedArrayFloat64:
				if ctor, ok := vm.GetGlobal("Float64Array"); ok {
					if ctor.Type() == TypeNativeFunctionWithProps {
						fn := ctor.AsNativeFunctionWithProps()
						if p, hit := fn.Properties.GetOwn("prototype"); hit {
							prototype = p.AsPlainObject()
						}
					}
				}
			case TypedArrayBigInt64:
				if ctor, ok := vm.GetGlobal("BigInt64Array"); ok {
					if ctor.Type() == TypeNativeFunctionWithProps {
						fn := ctor.AsNativeFunctionWithProps()
						if p, hit := fn.Properties.GetOwn("prototype"); hit {
							prototype = p.AsPlainObject()
						}
					}
				}
			case TypedArrayBigUint64:
				if ctor, ok := vm.GetGlobal("BigUint64Array"); ok {
					if ctor.Type() == TypeNativeFunctionWithProps {
						fn := ctor.AsNativeFunctionWithProps()
						if p, hit := fn.Properties.GetOwn("prototype"); hit {
							prototype = p.AsPlainObject()
						}
					}
				}
			}
		}
	default:
		return Undefined, false
	}

	// [[Get]] checks the object's own properties before its prototype's. Only
	// the TypeTypedArray case above did that; every other exotic kind walked
	// straight to the prototype, so a property the instance genuinely owned was
	// shadowed whenever the prototype happened to have one of the same name -
	// most visibly `constructor`, which made
	// `p.constructor = C; p.constructor` answer the intrinsic (and left
	// test262's built-ins/Promise/prototype/then/ctor-custom.js unreachable
	// even with correct SpeciesConstructor support).
	//
	// A RegExp's own accessor is left to opGetProp's RegExp step, which can
	// propagate a throwing getter; this helper has no error channel and would
	// otherwise swallow the throw and fall through to the prototype.
	if objVal.Type() == TypeRegExp {
		if props := OwnPropertiesTable(objVal); props != nil {
			if _, _, _, _, isAcc := props.GetOwnAccessor(propName); isAcc {
				return Undefined, false
			}
		}
	}
	if v, ok := vm.getOwnInstanceProperty(objVal, propName); ok {
		return v, true
	}

	if prototype != nil {
		// Walk the prototype chain to find the method (handles inheritance like TypedArray.prototype -> Uint8Array.prototype)
		current := prototype
		for current != nil {
			// Check for accessor (getter) first
			if getter, _, _, _, exists := current.GetOwnAccessor(propName); exists {
				if getter.Type() != TypeUndefined {
					// Call the getter with the original object as 'this'
					result, err := vm.Call(getter, objVal, nil)
					if err != nil {
						return Undefined, false
					}
					return result, true
				}
				// Accessor exists but no getter - return undefined
				return Undefined, true
			}
			// Check for regular property
			if method, exists := current.GetOwn(propName); exists {
				if EnableDetailedCacheStats {
					UpdatePrototypeStats("primitive_method", 0)
				}
				// Return raw method so caller can supply correct 'this' (works for both o.m() and borrowed calls)
				return method, true
			}
			// Move to parent prototype
			protoVal := current.GetPrototype()
			if protoVal.Type() == TypeNull || protoVal.Type() == TypeUndefined {
				break
			}
			current = protoVal.AsPlainObject()
		}
	}

	return Undefined, false
}

func (vm *VM) effectiveBuiltinPrototype(objVal Value) Value {
	switch objVal.Type() {
	case TypeArray:
		if objVal.Type() == TypeArray {
			arr := objVal.AsArray()
			if proto := arr.GetPrototype(); proto.IsObject() {
				return proto
			} else if proto.Type() == TypeNull {
				// An explicit Object.setPrototypeOf(arr, null) (#418) must
				// end the chain here, not fall back to the intrinsic below -
				// TypeNull is a deliberately-stored override, not "unset".
				return Null
			}
		}
		return vm.ArrayPrototype
	case TypeMap:
		if objVal.Type() == TypeMap {
			mp := objVal.AsMap()
			if proto := mp.GetPrototype(); proto.IsObject() {
				return proto
			} else if proto.Type() == TypeNull {
				return Null
			}
		}
		return vm.MapPrototype
	case TypeSet:
		if objVal.Type() == TypeSet {
			st := objVal.AsSet()
			if proto := st.GetPrototype(); proto.IsObject() {
				return proto
			} else if proto.Type() == TypeNull {
				return Null
			}
		}
		return vm.SetPrototype
	case TypeWeakRef:
		if objVal.Type() == TypeWeakRef {
			wr := objVal.AsWeakRef()
			if proto := wr.GetPrototype(); proto.IsObject() {
				return proto
			} else if proto.Type() == TypeNull {
				return Null
			}
		}
		return vm.WeakRefPrototype
	case TypeFinalizationRegistry:
		if fr := objVal.AsFinalizationRegistry(); fr != nil {
			if proto := fr.GetPrototype(); proto.IsObject() {
				return proto
			} else if proto.Type() == TypeNull {
				return Null
			}
		}
		return vm.FinalizationRegistryPrototype
	}
	return Undefined
}

func (vm *VM) getPropertyByKeyFromPrototypeChain(proto Value, key PropertyKey) (Value, bool) {
	for proto.Type() != TypeNull && proto.Type() != TypeUndefined {
		switch proto.Type() {
		case TypeObject:
			po := proto.AsPlainObject()
			if v, ok := po.GetOwnByKey(key); ok {
				return v, true
			}
			proto = po.GetPrototype()
		case TypeDictObject:
			if !key.isString() {
				return Undefined, false
			}
			dict := proto.AsDictObject()
			if v, ok := dict.GetOwn(key.name); ok {
				return v, true
			}
			proto = dict.GetPrototype()
		default:
			// Other kinds (an array, a function, ...) standing in as a
			// prototype: walk the rest of the chain generically (#571).
			if key.isString() {
				return vm.getInheritedGeneric(proto, key.name)
			}
			return Undefined, false
		}
	}
	return Undefined, false
}

func (vm *VM) hasPropertyByKeyFromPrototypeChain(proto Value, key PropertyKey) bool {
	_, ok := vm.getPropertyByKeyFromPrototypeChain(proto, key)
	return ok
}

// HasPropertyOnPrototypeChain reports whether key is found somewhere on
// objVal's prototype chain (e.g. Array.prototype and beyond, for a
// TypeArray objVal - see effectiveBuiltinPrototype for every builtin type
// this resolves a starting prototype for) - the "or inherited" half of
// HasProperty (`in`, Reflect.has), which an own-property-only check like
// ArrayHasOwnIndex/ArrayHasOwnNamedProperty deliberately does not cover.
// Exported so pkg/builtins (which cannot reach the unexported
// effectiveBuiltinPrototype/hasPropertyByKeyFromPrototypeChain/
// keyFromString directly - pkg/builtins imports pkg/vm, not the other way
// around) can implement the same "own property, else walk the prototype
// chain" precedence OpIn already uses, instead of silently treating every
// object type's own-property check as the complete answer.
func (vm *VM) HasPropertyOnPrototypeChain(objVal Value, key PropertyKey) bool {
	return vm.hasPropertyByKeyFromPrototypeChain(vm.effectiveBuiltinPrototype(objVal), key)
}

// HasPropertyOnGivenPrototypeChain is HasPropertyOnPrototypeChain for a
// caller that already knows which prototype value to start walking from
// (e.g. PromisePrototype or ObjectPrototype), rather than one
// effectiveBuiltinPrototype can derive purely from an object's own
// runtime type - effectiveBuiltinPrototype only resolves a starting
// prototype for Array/Map/Set/WeakRef/FinalizationRegistry, so it cannot
// serve every builtin kind a caller like Reflect.has needs to walk.
func (vm *VM) HasPropertyOnGivenPrototypeChain(proto Value, key PropertyKey) bool {
	return vm.hasPropertyByKeyFromPrototypeChain(proto, key)
}

// HasOwnFunctionIntrinsic reports whether a callable (Function, Closure,
// NativeFunction, NativeFunctionWithProps) has "name", "length", or
// "prototype" as an own property right now. name/length are synthesized
// lazily rather than stored in a Properties table, and tracked as deleted
// via DeletedName/DeletedLength rather than actually removed from
// anywhere (see MaterializeIntrinsicOwnProperties and
// object_init.go's GetOwnPropertyDescriptor, which this mirrors exactly).
//
// "prototype" is own only for TypeFunction/TypeClosure, and only when the
// function is not an arrow function (arrow functions are never
// constructible and never get a synthesized own "prototype" - see
// FunctionObject.IsArrowFunction). TypeNativeFunction never has one at
// all (a native method isn't a constructor); TypeNativeFunctionWithProps
// (a native CONSTRUCTOR like Array, Object, Map, ...) can have a real own
// "prototype", but as an actual entry in its own Properties table set at
// setup time, not a synthesized intrinsic - callers need to check that
// table themselves rather than treat "prototype" as automatically true
// for every callable kind (a real, previously-shipped bug: `"prototype"
// in nativeMethod` would incorrectly answer true for a plain native
// method that never had one).
//
// Returns false for name/length/prototype when the callable kind doesn't
// synthesize that particular one, and for any OTHER key entirely - a
// caller must still fall back to its own Properties-table and
// prototype-chain checks for those.
func HasOwnFunctionIntrinsic(target Value, name string) bool {
	switch target.Type() {
	case TypeFunction:
		fn := target.AsFunction()
		switch name {
		case "name":
			return !fn.DeletedName
		case "length":
			return !fn.DeletedLength
		case "prototype":
			return fn.hasIntrinsicPrototype()
		}
	case TypeClosure:
		fn := target.AsClosure().Fn
		switch name {
		case "name":
			return !fn.DeletedName
		case "length":
			return !fn.DeletedLength
		case "prototype":
			return fn.hasIntrinsicPrototype()
		}
	case TypeNativeFunction:
		nf := target.AsNativeFunction()
		switch name {
		case "name":
			return !nf.DeletedName
		case "length":
			return !nf.DeletedLength
		}
	case TypeNativeFunctionWithProps:
		nfp := target.AsNativeFunctionWithProps()
		switch name {
		case "name":
			return !nfp.DeletedName
		case "length":
			return !nfp.DeletedLength
		}
	}
	return false
}

// HasFunctionPrototypeProperty is hasFunctionPrototypeProperty, exported
// for pkg/builtins: Reflect.has's callable cases (Function, Closure,
// NativeFunction, NativeFunctionWithProps, BoundFunction) need the exact
// same "own side table, then FunctionPrototype" fallback OpIn's own
// callable cases already use internally, for a string key.
func (vm *VM) HasFunctionPrototypeProperty(propKey string) bool {
	return vm.hasFunctionPrototypeProperty(propKey)
}

// HasFunctionPrototypeSymbolProperty is HasFunctionPrototypeProperty for a
// symbol key (e.g. Symbol.hasInstance), exported for pkg/builtins so
// Reflect.has's callable case can use the exact same walk OpIn's own
// callable cases use internally (vm.go's hasFunctionPrototypeSymbolProperty)
// instead of unconditionally answering false for any symbol key beyond a
// callable's own side table - which would otherwise have `in` (which does
// walk this chain) disagree with Reflect.has for an inherited symbol
// property, the same "in disagrees with Reflect.has" bug class fixed
// elsewhere in this function for string keys.
func (vm *VM) HasFunctionPrototypeSymbolProperty(key PropertyKey) bool {
	return vm.hasFunctionPrototypeSymbolProperty(key)
}

// handleSpecialProperties handles special properties like .length
func (vm *VM) handleSpecialProperties(objVal Value, propName string) (Value, bool) {
	// Handle undefined/null objects
	if objVal.Type() == TypeUndefined || objVal.Type() == TypeNull {
		return Undefined, false
	}

	if propName == "length" {
		switch objVal.Type() {
		case TypeArray:
			arr := AsArray(objVal)
			return Number(float64(arr.Length())), true
		case TypeString:
			str := AsString(objVal)
			// Use UTF-16 code unit count for correct JavaScript string length
			return Number(float64(UTF16Length(str))), true
		}
	}
	// arguments' length and callee resolve through ArgumentsOwnProperty in
	// opGetProp (redefinition, deletion, strict callee's accessor - #535).

	if propName == "size" {
		switch objVal.Type() {
		case TypeMap:
			mapObj := AsMap(objVal)
			return Number(float64(mapObj.Size())), true
		case TypeSet:
			setObj := AsSet(objVal)
			return Number(float64(setObj.Size())), true
		}
	}

	// Handle RegExp own properties
	if objVal.Type() == TypeRegExp {
		regexObj := objVal.AsRegExpObject()
		if regexObj != nil {
			if propName == "lastIndex" {
				return regexObj.LastIndexValue(), true
			}
		}
	}

	// Handle ArrayBuffer properties
	if objVal.Type() == TypeArrayBuffer {
		buffer := objVal.AsArrayBuffer()
		if buffer != nil {
			switch propName {
			case "byteLength":
				return Number(float64(len(buffer.GetData()))), true
			case "maxByteLength":
				if buffer.IsDetached() {
					return Number(0), true
				}
				if buffer.IsResizable() {
					return Number(float64(buffer.MaxByteLength())), true
				}
				return Number(float64(len(buffer.GetData()))), true
			case "resizable":
				return BooleanValue(buffer.IsResizable()), true
			}
		}
	}

	// Handle SharedArrayBuffer properties
	if objVal.Type() == TypeSharedArrayBuffer {
		buffer := objVal.AsSharedArrayBuffer()
		if buffer != nil {
			switch propName {
			case "byteLength":
				return Number(float64(buffer.ByteLength())), true
			case "maxByteLength":
				if buffer.IsGrowable() {
					return Number(float64(buffer.MaxByteLength())), true
				}
				return Number(float64(buffer.ByteLength())), true
			case "growable":
				return BooleanValue(buffer.IsGrowable()), true
			}
		}
	}

	// Handle TypedArray properties
	if objVal.Type() == TypeTypedArray {
		ta := objVal.AsTypedArray()
		if ta != nil {
			switch propName {
			case "length":
				if ta.IsOutOfBounds() {
					return IntegerValue(0), true
				}
				return Number(float64(ta.GetLength())), true
			case "byteLength":
				if ta.IsOutOfBounds() {
					return IntegerValue(0), true
				}
				return Number(float64(ta.GetByteLength())), true
			case "byteOffset":
				if ta.IsOutOfBounds() {
					return IntegerValue(0), true
				}
				return Number(float64(ta.GetByteOffset())), true
			case "buffer":
				if ta.IsSharedBuffer() {
					return Value{typ: TypeSharedArrayBuffer, obj: unsafe.Pointer(ta.GetSharedBuffer())}, true
				}
				return Value{typ: TypeArrayBuffer, obj: unsafe.Pointer(ta.GetBuffer())}, true
			case "BYTES_PER_ELEMENT":
				return Number(float64(ta.GetBytesPerElement())), true
			}
		}
	}

	// Handle DataView properties. These are declared as accessors on
	// DataView.prototype (see dataview_init.go) for the sake of
	// Object.getOwnPropertyDescriptor and similar reflection, but ordinary
	// `dv.byteLength` property reads go through the generic DataView
	// prototype-chain walk in op_getprop.go, which - like the other exotic
	// object kinds here - doesn't invoke accessor getters. Short-circuit
	// those three here instead, matching the other buffer/view kinds above.
	// Note: unlike the real getters in dataview_init.go, an out-of-bounds
	// view here returns 0 rather than throwing TypeError.
	if objVal.Type() == TypeDataView {
		dv := objVal.AsDataView()
		if dv != nil {
			switch propName {
			case "byteLength":
				if dv.IsOutOfBounds() {
					return IntegerValue(0), true
				}
				return Number(float64(dv.GetByteLength())), true
			case "byteOffset":
				if dv.IsOutOfBounds() {
					return IntegerValue(0), true
				}
				return Number(float64(dv.GetByteOffset())), true
			case "buffer":
				if dv.IsSharedBuffer() {
					return Value{typ: TypeSharedArrayBuffer, obj: unsafe.Pointer(dv.GetSharedBuffer())}, true
				}
				return Value{typ: TypeArrayBuffer, obj: unsafe.Pointer(dv.GetBuffer())}, true
			}
		}
	}

	return Undefined, false
}

// traversePrototypeChain walks up the prototype chain looking for a property
func (vm *VM) traversePrototypeChain(obj *PlainObject, propName string, cacheKey int) (Value, int, bool) {
	depth := 0
	current := obj

	for current != nil && depth < 10 { // Prevent infinite loops
		// Check own properties
		if val, exists := current.GetOwn(propName); exists {
			return val, depth, true
		}

		// Move up the prototype chain
		protoVal := current.GetPrototype()
		if !protoVal.IsObject() {
			break
		}

		current = protoVal.AsPlainObject()
		depth++
	}

	return Undefined, 0, false
}

// resolvePropertyWithCache performs cached property resolution with prototype chain support
func (vm *VM) resolvePropertyWithCache(objVal Value, propName string, cache *PropInlineCache, cacheKey int) (Value, bool) {
	// Check if we have prototype caching enabled
	var protoCache *PrototypeCache
	if EnablePrototypeCache {
		protoCache = GetOrCreatePrototypeCache(cacheKey)
	}

	// For PlainObjects, check both regular cache and prototype cache
	if objVal.Type() == TypeObject {
		po := AsPlainObject(objVal)

		// Check prototype cache first if enabled
		if protoCache != nil {
			if entry, hit := protoCache.Lookup(po.shape); hit {
				UpdatePrototypeStats("proto_hit", entry.prototypeDepth)

				if entry.isMethod && entry.boundMethod.Type() != TypeUndefined {
					UpdatePrototypeStats("bound_method_cached", 0)
					return entry.boundMethod, true
				}

				// Property found in cached prototype
				if entry.prototypeObj != nil && entry.offset < len(entry.prototypeObj.properties) {
					// Also update inline cache with proto holder guard
					if cache != nil {
						isAcc := false
						if entry.offset < len(entry.prototypeObj.shape.fields) {
							isAcc = entry.prototypeObj.shape.fields[entry.offset].isAccessor
						}
						cache.updateCacheProto(po, propName, entry.prototypeObj.shape, entry.offset, int8(entry.prototypeDepth), isAcc)
					}
					return entry.prototypeObj.properties[entry.offset], true
				}
			}
		}

		// Fall back to traversing prototype chain
		if val, depth, found := vm.traversePrototypeChain(po, propName, cacheKey); found {
			// Cache the result if prototype caching is enabled
			if protoCache != nil && depth > 0 {
				// Find the prototype object where property was found
				current := po
				for i := 0; i < depth && current != nil; i++ {
					protoVal := current.GetPrototype()
					if protoVal.IsObject() {
						current = protoVal.AsPlainObject()
					}
				}

				if current != nil {
					// Find offset in prototype
					offset := -1
					if i := current.shape.lookupStringField(propName); i >= 0 {
						field := current.shape.fields[i]
						offset = field.offset
					}

					if offset >= 0 {
						protoCache.Update(po.shape, current, depth, offset, Undefined, false)
						if cache != nil {
							isAcc := false
							if offset < len(current.shape.fields) {
								isAcc = current.shape.fields[offset].isAccessor
							}
							cache.updateCacheProto(po, propName, current.shape, offset, int8(depth), isAcc)
						}
					}
				}
			}

			if EnableDetailedCacheStats && depth > 0 {
				UpdatePrototypeStats("proto_hit", depth)
			}

			return val, true
		}

		if EnableDetailedCacheStats {
			UpdatePrototypeStats("proto_miss", 0)
		}
	}

	return Undefined, false
}

// resolvePropertyMeta resolves a property and returns holder object, offset within holder, and accessor flag.
// It also updates the inline cache (and prototype cache when enabled) similarly to resolvePropertyWithCache.
func (vm *VM) resolvePropertyMeta(objVal Value, propName string, cache *PropInlineCache, cacheKey int) (*PlainObject, int, bool, bool) {
	// Only meaningful for PlainObject
	if objVal.Type() != TypeObject {
		return nil, -1, false, false
	}

	po := AsPlainObject(objVal)

	// 1) Own property fast detection via shape scan
	if i := po.shape.lookupStringField(propName); i >= 0 {
		f := po.shape.fields[i]
		// Inline cache update for own property happens at caller
		return po, f.offset, f.isAccessor, true
	}

	// 2) Prototype cache lookup when enabled
	var protoCache *PrototypeCache
	if EnablePrototypeCache {
		protoCache = GetOrCreatePrototypeCache(cacheKey)
	}
	if protoCache != nil {
		if entry, hit := protoCache.Lookup(po.shape); hit {
			UpdatePrototypeStats("proto_hit", entry.prototypeDepth)
			if entry.prototypeObj != nil && entry.offset < len(entry.prototypeObj.properties) {
				if cache != nil {
					isAcc := false
					if entry.offset < len(entry.prototypeObj.shape.fields) {
						isAcc = entry.prototypeObj.shape.fields[entry.offset].isAccessor
					}
					cache.updateCacheProto(po, propName, entry.prototypeObj.shape, entry.offset, int8(entry.prototypeDepth), isAcc)
				}
				return entry.prototypeObj, entry.offset, entry.prototypeObj.shape.fields[entry.offset].isAccessor, true
			}
		}
	}

	// 3) Traverse prototype chain
	depth := 0
	current := po
	for current != nil && depth < 10 {
		// Already checked own properties of base; skip this iteration for depth 0
		if depth > 0 {
			if i := current.shape.lookupStringField(propName); i >= 0 {
				f := current.shape.fields[i]
				// Update caches
				if protoCache != nil {
					protoCache.Update(po.shape, current, depth, f.offset, Undefined, false)
				}
				if cache != nil {
					cache.updateCacheProto(po, propName, current.shape, f.offset, int8(depth), f.isAccessor)
				}
				return current, f.offset, f.isAccessor, true
			}
		}
		pv := current.GetPrototype()
		if pv.Type() == TypeObject {
			current = pv.AsPlainObject()
			depth++
		} else if pv.Type() == TypeClosure || pv.Type() == TypeFunction || pv.Type() == TypeNativeFunction || pv.Type() == TypeNativeFunctionWithProps {
			// Functions can be prototypes - check their own properties
			found := false
			switch pv.Type() {
			case TypeClosure:
				closure := pv.AsClosure()
				if closure.Properties != nil {
					if _, exists := closure.Properties.GetOwn(propName); exists {
						found = true
					}
				}
				if !found && closure.Fn.Properties != nil {
					if _, exists := closure.Fn.Properties.GetOwn(propName); exists {
						found = true
					}
				}
			case TypeFunction:
				fn := pv.AsFunction()
				if fn.Properties != nil {
					if _, exists := fn.Properties.GetOwn(propName); exists {
						found = true
					}
				}
			case TypeNativeFunction:
				nf := pv.AsNativeFunction()
				if nf != nil && nf.Properties != nil {
					if _, exists := nf.Properties.GetOwn(propName); exists {
						found = true
					}
				}
			case TypeNativeFunctionWithProps:
				nfp := pv.AsNativeFunctionWithProps()
				if _, exists := nfp.Properties.GetOwn(propName); exists {
					found = true
				}
			}
			if found {
				// Found on function prototype - return nil holder to signal non-cacheable
				return nil, -1, false, false
			}
			// Continue to Function.prototype's properties (functions inherit from it)
			if vm.FunctionPrototype.Type() == TypeNativeFunctionWithProps {
				funcProtoPO := vm.FunctionPrototype.AsNativeFunctionWithProps().Properties
				current = funcProtoPO
				depth++
				continue
			} else if vm.FunctionPrototype.Type() == TypeObject {
				current = vm.FunctionPrototype.AsPlainObject()
				depth++
				continue
			}
			break
		} else {
			break
		}
	}

	if EnableDetailedCacheStats {
		UpdatePrototypeStats("proto_miss", 0)
	}
	return nil, -1, false, false
}
