package builtins

import (
	"math/big"

	"github.com/nooga/paserati/pkg/types"
	"github.com/nooga/paserati/pkg/vm"
)

// TypedArrayInitializer sets up the abstract %TypedArray% intrinsic.
// This is the parent of all TypedArray constructors (Int8Array, Uint8Array, etc.)
type TypedArrayInitializer struct{}

func (i *TypedArrayInitializer) Name() string {
	return "TypedArray"
}

func (i *TypedArrayInitializer) Priority() int {
	return 415 // Before individual TypedArrays but after ArrayBuffer
}

func (i *TypedArrayInitializer) InitTypes(ctx *TypeContext) error {
	// Create TypedArray.prototype type with all common methods
	typedArrayProtoType := typedArrayInstanceType(ctx, types.NewObjectType(), types.Any)

	// Create TypedArray constructor type (abstract - cannot be called directly)
	typedArrayCtorType := types.NewObjectType().
		WithProperty("from", types.NewSimpleFunction([]types.Type{types.Any}, types.Any)).
		WithProperty("of", types.NewSimpleFunction([]types.Type{}, types.Any)).
		WithProperty("prototype", typedArrayProtoType)

	return ctx.DefineGlobal("TypedArray", typedArrayCtorType)
}

func (i *TypedArrayInitializer) InitRuntime(ctx *RuntimeContext) error {
	vmInstance := ctx.VM

	// Create TypedArray.prototype inheriting from Object.prototype
	typedArrayProto := vm.NewObject(vmInstance.ObjectPrototype).AsPlainObject()

	// Set up all the common TypedArray prototype methods with proper error checking
	setupTypedArrayPrototypeWithErrors(typedArrayProto, vmInstance)

	// Add Symbol.iterator to TypedArray.prototype (must point to values method)
	// Per ECMAScript spec, %TypedArray%.prototype[@@iterator] is the same function as %TypedArray%.prototype.values
	if valuesMethod, ok := typedArrayProto.GetOwn("values"); ok {
		w, e, c := true, false, true // writable, not enumerable, configurable
		typedArrayProto.DefineOwnPropertyByKey(vm.NewSymbolKey(SymbolIterator), valuesMethod, &w, &e, &c)
	}

	// Per ECMAScript spec, buffer/byteLength/byteOffset/length accessors live on %TypedArray%.prototype
	// (NOT on each subtype prototype). Property attributes: { [[Enumerable]]: false, [[Configurable]]: true }
	{
		eFalse, cTrue := false, true

		// buffer getter
		bufferGetter := vm.NewNativeFunction(0, false, "get buffer", func(args []vm.Value) (vm.Value, error) {
			thisArray := vmInstance.GetThis()
			ta := thisArray.AsTypedArray()
			if ta == nil {
				return vm.Undefined, vmInstance.NewTypeError("get TypedArray.prototype.buffer called on incompatible receiver")
			}
			if ta.IsSharedBuffer() {
				return vm.NewSharedArrayBufferFromObject(ta.GetSharedBuffer()), nil
			}
			return vm.NewArrayBufferFromObject(ta.GetBuffer()), nil
		})
		typedArrayProto.DefineAccessorProperty("buffer", bufferGetter, true, vm.Undefined, false, &eFalse, &cTrue)

		// byteLength getter
		byteLengthGetter := vm.NewNativeFunction(0, false, "get byteLength", func(args []vm.Value) (vm.Value, error) {
			thisArray := vmInstance.GetThis()
			ta := thisArray.AsTypedArray()
			if ta == nil {
				return vm.Undefined, vmInstance.NewTypeError("get TypedArray.prototype.byteLength called on incompatible receiver")
			}
			if ta.IsOutOfBounds() {
				return vm.IntegerValue(0), nil
			}
			return vm.Number(float64(ta.GetByteLength())), nil
		})
		typedArrayProto.DefineAccessorProperty("byteLength", byteLengthGetter, true, vm.Undefined, false, &eFalse, &cTrue)

		// byteOffset getter
		byteOffsetGetter := vm.NewNativeFunction(0, false, "get byteOffset", func(args []vm.Value) (vm.Value, error) {
			thisArray := vmInstance.GetThis()
			ta := thisArray.AsTypedArray()
			if ta == nil {
				return vm.Undefined, vmInstance.NewTypeError("get TypedArray.prototype.byteOffset called on incompatible receiver")
			}
			if ta.IsOutOfBounds() {
				return vm.IntegerValue(0), nil
			}
			return vm.Number(float64(ta.GetByteOffset())), nil
		})
		typedArrayProto.DefineAccessorProperty("byteOffset", byteOffsetGetter, true, vm.Undefined, false, &eFalse, &cTrue)

		// length getter
		lengthGetter := vm.NewNativeFunction(0, false, "get length", func(args []vm.Value) (vm.Value, error) {
			thisArray := vmInstance.GetThis()
			ta := thisArray.AsTypedArray()
			if ta == nil {
				return vm.Undefined, vmInstance.NewTypeError("get TypedArray.prototype.length called on incompatible receiver")
			}
			if ta.IsOutOfBounds() {
				return vm.IntegerValue(0), nil
			}
			return vm.Number(float64(ta.GetLength())), nil
		})
		typedArrayProto.DefineAccessorProperty("length", lengthGetter, true, vm.Undefined, false, &eFalse, &cTrue)
	}

	// Add Symbol.toStringTag getter to TypedArray.prototype
	// Per ECMAScript spec, this is a getter that returns the TypedArray's name (e.g., "Float64Array")
	// Property descriptor: { [[Get]]: getter, [[Enumerable]]: false, [[Configurable]]: true }
	toStringTagGetter := vm.NewNativeFunction(0, false, "get [Symbol.toStringTag]", func(args []vm.Value) (vm.Value, error) {
		thisVal := vmInstance.GetThis()
		ta := thisVal.AsTypedArray()
		if ta == nil {
			return vm.Undefined, nil
		}
		return vm.NewString(ta.GetElementType().Name()), nil
	})
	e, c := false, true // not enumerable, configurable
	typedArrayProto.DefineAccessorPropertyByKey(vm.NewSymbolKey(SymbolToStringTag), toStringTagGetter, true, vm.Undefined, false, &e, &c)

	// Store the prototype in VM for inheritance
	vmInstance.TypedArrayPrototype = vm.NewValueFromPlainObject(typedArrayProto)

	// Create the abstract TypedArray constructor
	// Calling TypedArray() directly should throw a TypeError
	typedArrayCtor := vm.NewConstructorWithProps(0, true, "TypedArray", func(args []vm.Value) (vm.Value, error) {
		return vm.Undefined, vmInstance.NewTypeError("Abstract class TypedArray not directly constructable")
	})

	// Add prototype property
	typedArrayCtor.AsNativeFunctionWithProps().Properties.DefineFixedProperty("prototype", vm.NewValueFromPlainObject(typedArrayProto))

	// Add TypedArray.from() static method
	typedArrayCtor.AsNativeFunctionWithProps().Properties.SetOwnNonEnumerable("from", vm.NewNativeFunction(1, false, "from", func(args []vm.Value) (vm.Value, error) {
		return finishNative(typedArrayFrom(vmInstance, args))
	}))

	// Add TypedArray.of() static method
	typedArrayCtor.AsNativeFunctionWithProps().Properties.SetOwnNonEnumerable("of", vm.NewNativeFunction(0, true, "of", func(args []vm.Value) (vm.Value, error) {
		return finishNative(typedArrayOf(vmInstance, args))
	}))

	// Set constructor property on prototype
	typedArrayProto.SetOwnNonEnumerable("constructor", typedArrayCtor)

	// Store the constructor in VM for inheritance by specific TypedArray constructors
	vmInstance.TypedArrayConstructor = typedArrayCtor

	// Register TypedArray constructor as global
	defineSpeciesAccessor(vmInstance, typedArrayCtor.AsNativeFunctionWithProps().Properties)

	return ctx.DefineGlobal("TypedArray", typedArrayCtor)
}

// setupTypedArrayPrototypeWithErrors adds common TypedArray prototype methods with proper error checking.
func setupTypedArrayPrototypeWithErrors(proto *vm.PlainObject, vmInstance *vm.VM) {
	// Helper function to validate TypedArray 'this' value
	validateTypedArray := func(thisVal vm.Value, methodName string) (*vm.TypedArrayObject, error) {
		ta := thisVal.AsTypedArray()
		if ta == nil {
			return nil, vmInstance.NewTypeError(methodName + " called on non-TypedArray object")
		}
		if ta.IsOutOfBounds() {
			return nil, vmInstance.NewTypeError("Cannot perform " + methodName + " on a detached ArrayBuffer")
		}
		return ta, nil
	}

	// Helper function for ToIntegerOrInfinity - throws TypeError for Symbol
	// Uses VM's ToInteger to properly call user-defined valueOf methods.
	// EnterHelperCall/ExitHelperCall bracket the call so that a thrown
	// exception unwinding through a try/catch further up the JS call stack
	// is recorded via IsHandlerFound() instead of being resolved (and
	// vm.unwinding cleared) before this native call even returns - without
	// it, a later argument's valueOf() would still run after an earlier
	// one threw (see e.g. copyWithin's "ToInteger(start) runs before
	// ToInteger(end)" ordering tests).
	toIntegerOrInfinity := func(val vm.Value) (int, error) {
		if val.Type() == vm.TypeSymbol {
			return 0, vmInstance.NewTypeError("Cannot convert a Symbol value to a number")
		}
		vmInstance.EnterHelperCall()
		result := vmInstance.ToInteger(val)
		vmInstance.ExitHelperCall()
		// Check if valueOf threw an error (vm is unwinding, or a handler for
		// it was already found further up the call stack)
		if vmInstance.IsUnwinding() || vmInstance.IsHandlerFound() {
			return 0, ErrVMUnwinding
		}
		return result, nil
	}

	// TypedArraySpeciesCreate implements ECMAScript 22.2.4.7 TypedArraySpeciesCreate
	// It creates a new TypedArray using the species constructor if available
	// Returns the new TypedArray value and any error
	typedArraySpeciesCreate := func(thisVal vm.Value, elementType vm.TypedArrayKind, elements []vm.Value) (vm.Value, error) {
		if thisVal.AsTypedArray() == nil {
			return vm.NewTypedArray(elementType, elements, 0, 0), nil
		}
		newTA, result, err := typedArraySpeciesCreateLen(vmInstance, thisVal, len(elements))
		if err != nil {
			return vm.Undefined, err
		}
		for i, elem := range elements {
			if err := vmInstance.TypedArraySetElement(newTA, float64(i), elem); err != nil {
				return vm.Undefined, err
			}
		}
		return result, nil
	}

	// Helper function for ToBigInt - throws TypeError for null, undefined, Number, Symbol
	// ECMAScript 7.1.13 ToBigInt
	// Declared as a var (not :=) so its own body can recurse into it after
	// ToPrimitive reduces an object to a primitive.
	var toBigInt func(val vm.Value) (vm.Value, error)
	toBigInt = func(val vm.Value) (vm.Value, error) {
		// Check for Number first (before type switch since IsNumber covers multiple internal types)
		if val.IsNumber() {
			return vm.Undefined, vmInstance.NewTypeError("Cannot convert a Number to a BigInt")
		}
		switch val.Type() {
		case vm.TypeUndefined:
			return vm.Undefined, vmInstance.NewTypeError("Cannot convert undefined to a BigInt")
		case vm.TypeNull:
			return vm.Undefined, vmInstance.NewTypeError("Cannot convert null to a BigInt")
		case vm.TypeSymbol:
			return vm.Undefined, vmInstance.NewTypeError("Cannot convert a Symbol value to a BigInt")
		case vm.TypeBigInt:
			return val, nil
		case vm.TypeBoolean:
			if val == vm.True {
				return vm.NewBigInt(big.NewInt(1)), nil
			}
			return vm.NewBigInt(big.NewInt(0)), nil
		case vm.TypeString:
			n, ok := vm.StringToBigInt(val.ToString())
			if !ok {
				return vm.Undefined, vmInstance.NewSyntaxError("Cannot convert " + val.ToString() + " to a BigInt")
			}
			return vm.NewBigInt(n), nil
		default:
			// Objects: call ToPrimitive("number") first, which may run a
			// user-defined valueOf()/toString() - bracketed so a thrown
			// exception (or one detected further up the call stack) is
			// reported via ErrVMUnwinding instead of silently coercing to 0.
			vmInstance.EnterHelperCall()
			prim := vmInstance.ToPrimitive(val, "number")
			vmInstance.ExitHelperCall()
			if vmInstance.IsUnwinding() || vmInstance.IsHandlerFound() {
				return vm.Undefined, ErrVMUnwinding
			}
			if prim.IsObject() || prim.IsCallable() {
				// ToPrimitive didn't actually reduce it; avoid infinite recursion.
				return vm.NewBigInt(big.NewInt(0)), nil
			}
			return toBigInt(prim)
		}
	}

	// Helper to check if TypedArray is a BigInt array
	isBigIntArray := func(ta *vm.TypedArrayObject) bool {
		kind := ta.GetElementType()
		return kind == vm.TypedArrayBigInt64 || kind == vm.TypedArrayBigUint64
	}

	// toNumberChecked converts to a number the way fill()/set() need: it runs
	// a user-defined valueOf()/toString() via ToPrimitive (which may detach
	// the buffer, throw, or be caught by a handler further up the call
	// stack), bracketed the same way toIntegerOrInfinity is.
	toNumberChecked := func(val vm.Value) (float64, error) {
		if val.Type() == vm.TypeSymbol {
			return 0, vmInstance.NewTypeError("Cannot convert a Symbol value to a number")
		}
		vmInstance.EnterHelperCall()
		n := vmInstance.ToNumber(val)
		vmInstance.ExitHelperCall()
		if vmInstance.IsUnwinding() || vmInstance.IsHandlerFound() {
			return 0, ErrVMUnwinding
		}
		return n, nil
	}

	// convertFillValue implements the ToBigInt/ToNumber(value) step shared by
	// fill() (and, in spirit, set()): which conversion applies depends on the
	// target TypedArray's content type.
	convertFillValue := func(ta *vm.TypedArrayObject, val vm.Value) (vm.Value, error) {
		if isBigIntArray(ta) {
			return toBigInt(val)
		}
		n, err := toNumberChecked(val)
		if err != nil {
			return vm.Undefined, err
		}
		return vm.Number(n), nil
	}

	// at(index) - returns element at index (supports negative indices)
	proto.SetOwnNonEnumerable("at", vm.NewNativeFunction(1, false, "at", func(args []vm.Value) (vm.Value, error) {
		thisArray := vmInstance.GetThis()
		ta, err := validateTypedArray(thisArray, "%TypedArray%.prototype.at")
		if err != nil {
			return vm.Undefined, err
		}

		length := ta.GetLength()
		if length == 0 || len(args) == 0 {
			return vm.Undefined, nil
		}

		index, err := toIntegerOrInfinity(args[0])
		if err != nil {
			if err == ErrVMUnwinding {
				return vm.Undefined, nil
			}
			return vm.Undefined, err
		}
		if index < 0 {
			index = length + index
		}
		if index < 0 || index >= length {
			return vm.Undefined, nil
		}

		return ta.GetElement(index), nil
	}))

	// indexOf(searchElement, fromIndex?) - returns first index of element
	proto.SetOwnNonEnumerable("indexOf", vm.NewNativeFunction(1, false, "indexOf", func(args []vm.Value) (vm.Value, error) {
		ta, err := validateTypedArray(vmInstance.GetThis(), "%TypedArray%.prototype.indexOf")
		if err != nil {
			return vm.Undefined, err
		}
		return finishNative(typedArraySearch(vmInstance, ta, args, "indexOf"))
	}))

	// lastIndexOf(searchElement, fromIndex?) - returns last index of element
	proto.SetOwnNonEnumerable("lastIndexOf", vm.NewNativeFunction(1, false, "lastIndexOf", func(args []vm.Value) (vm.Value, error) {
		ta, err := validateTypedArray(vmInstance.GetThis(), "%TypedArray%.prototype.lastIndexOf")
		if err != nil {
			return vm.Undefined, err
		}
		return finishNative(typedArraySearch(vmInstance, ta, args, "lastIndexOf"))
	}))

	// includes(searchElement, fromIndex?) - returns true if element is found
	proto.SetOwnNonEnumerable("includes", vm.NewNativeFunction(1, false, "includes", func(args []vm.Value) (vm.Value, error) {
		ta, err := validateTypedArray(vmInstance.GetThis(), "%TypedArray%.prototype.includes")
		if err != nil {
			return vm.Undefined, err
		}
		return finishNative(typedArraySearch(vmInstance, ta, args, "includes"))
	}))

	// join(separator?) - joins elements into a string
	proto.SetOwnNonEnumerable("join", vm.NewNativeFunction(1, false, "join", func(args []vm.Value) (vm.Value, error) {
		thisArray := vmInstance.GetThis()
		ta, err := validateTypedArray(thisArray, "%TypedArray%.prototype.join")
		if err != nil {
			return vm.Undefined, err
		}

		// Per spec, len is captured before ToString(separator), which may
		// run user code (toString/valueOf) that detaches/shrinks the buffer
		// - see detached-buffer-during-fromIndex-returns-single-comma.js.
		length := ta.GetLength()

		separator := ","
		if len(args) > 0 && !args[0].IsUndefined() {
			// ToString(separator) via the VM so a user-defined toString()/
			// valueOf() actually runs (it may detach the buffer - element
			// reads below already return undefined for a detached buffer,
			// which join treats as the empty string per spec).
			s, serr := getStringValueWithVM(vmInstance, args[0])
			if serr != nil {
				if serr == ErrVMUnwinding {
					return vm.Undefined, nil
				}
				return vm.Undefined, serr
			}
			separator = s
		}

		if length == 0 {
			return vm.NewString(""), nil
		}

		result := ""
		for i := 0; i < length; i++ {
			if i > 0 {
				result += separator
			}
			elem := ta.GetElement(i)
			if !elem.IsUndefined() && elem.Type() != vm.TypeNull {
				result += elem.ToString()
			}
		}

		return vm.NewString(result), nil
	}))

	// %TypedArray%.prototype.toString is the same function object as
	// Array.prototype.toString (23.2.3.32).
	if vmInstance.ArrayPrototype.Type() == vm.TypeObject {
		if fn, ok := vmInstance.ArrayPrototype.AsPlainObject().GetOwn("toString"); ok {
			proto.SetOwnNonEnumerable("toString", fn)
		}
	}

	// reverse() - reverses in place
	proto.SetOwnNonEnumerable("reverse", vm.NewNativeFunction(0, false, "reverse", func(args []vm.Value) (vm.Value, error) {
		thisArray := vmInstance.GetThis()
		ta, err := validateTypedArray(thisArray, "%TypedArray%.prototype.reverse")
		if err != nil {
			return vm.Undefined, err
		}

		length := ta.GetLength()
		for i := 0; i < length/2; i++ {
			j := length - 1 - i
			temp := ta.GetElement(i)
			ta.SetElement(i, ta.GetElement(j))
			ta.SetElement(j, temp)
		}

		return thisArray, nil
	}))

	// forEach(callback, thisArg?) - calls callback for each element
	proto.SetOwnNonEnumerable("forEach", vm.NewNativeFunction(1, false, "forEach", func(args []vm.Value) (vm.Value, error) {
		thisArray := vmInstance.GetThis()
		ta, err := validateTypedArray(thisArray, "%TypedArray%.prototype.forEach")
		if err != nil {
			return vm.Undefined, err
		}

		if len(args) == 0 || !args[0].IsCallable() {
			return vm.Undefined, vmInstance.NewTypeError("%TypedArray%.prototype.forEach callback is not a function")
		}

		callback := args[0]
		var thisArg vm.Value
		if len(args) >= 2 {
			thisArg = args[1]
		} else {
			thisArg = vm.Undefined
		}

		length := ta.GetLength()
		for i := 0; i < length; i++ {
			elem := ta.GetElement(i)
			_, err := vmInstance.CallArgs3(callback, thisArg, elem, vm.Number(float64(i)), thisArray)
			if err != nil {
				return vm.Undefined, err
			}
		}

		return vm.Undefined, nil
	}))

	// every(callback, thisArg?) - returns true if callback returns true for all elements
	proto.SetOwnNonEnumerable("every", vm.NewNativeFunction(1, false, "every", func(args []vm.Value) (vm.Value, error) {
		thisArray := vmInstance.GetThis()
		ta, err := validateTypedArray(thisArray, "%TypedArray%.prototype.every")
		if err != nil {
			return vm.Undefined, err
		}

		if len(args) == 0 || !args[0].IsCallable() {
			return vm.Undefined, vmInstance.NewTypeError("%TypedArray%.prototype.every callback is not a function")
		}

		callback := args[0]
		var thisArg vm.Value
		if len(args) >= 2 {
			thisArg = args[1]
		} else {
			thisArg = vm.Undefined
		}

		length := ta.GetLength()
		for i := 0; i < length; i++ {
			elem := ta.GetElement(i)
			result, err := vmInstance.CallArgs3(callback, thisArg, elem, vm.Number(float64(i)), thisArray)
			if err != nil {
				return vm.Undefined, err
			}
			if result.IsFalsey() {
				return vm.False, nil
			}
		}

		return vm.True, nil
	}))

	// some(callback, thisArg?) - returns true if callback returns true for any element
	proto.SetOwnNonEnumerable("some", vm.NewNativeFunction(1, false, "some", func(args []vm.Value) (vm.Value, error) {
		thisArray := vmInstance.GetThis()
		ta, err := validateTypedArray(thisArray, "%TypedArray%.prototype.some")
		if err != nil {
			return vm.Undefined, err
		}

		if len(args) == 0 || !args[0].IsCallable() {
			return vm.Undefined, vmInstance.NewTypeError("%TypedArray%.prototype.some callback is not a function")
		}

		callback := args[0]
		var thisArg vm.Value
		if len(args) >= 2 {
			thisArg = args[1]
		} else {
			thisArg = vm.Undefined
		}

		length := ta.GetLength()
		for i := 0; i < length; i++ {
			elem := ta.GetElement(i)
			result, err := vmInstance.CallArgs3(callback, thisArg, elem, vm.Number(float64(i)), thisArray)
			if err != nil {
				return vm.Undefined, err
			}
			if !result.IsFalsey() {
				return vm.True, nil
			}
		}

		return vm.False, nil
	}))

	// find(callback, thisArg?) - returns first element where callback returns true
	proto.SetOwnNonEnumerable("find", vm.NewNativeFunction(1, false, "find", func(args []vm.Value) (vm.Value, error) {
		thisArray := vmInstance.GetThis()
		ta, err := validateTypedArray(thisArray, "%TypedArray%.prototype.find")
		if err != nil {
			return vm.Undefined, err
		}

		if len(args) == 0 || !args[0].IsCallable() {
			return vm.Undefined, vmInstance.NewTypeError("%TypedArray%.prototype.find callback is not a function")
		}

		callback := args[0]
		var thisArg vm.Value
		if len(args) >= 2 {
			thisArg = args[1]
		} else {
			thisArg = vm.Undefined
		}

		length := ta.GetLength()
		for i := 0; i < length; i++ {
			elem := ta.GetElement(i)
			result, err := vmInstance.CallArgs3(callback, thisArg, elem, vm.Number(float64(i)), thisArray)
			if err != nil {
				return vm.Undefined, err
			}
			if !result.IsFalsey() {
				return elem, nil
			}
		}

		return vm.Undefined, nil
	}))

	// findIndex(callback, thisArg?) - returns first index where callback returns true
	proto.SetOwnNonEnumerable("findIndex", vm.NewNativeFunction(1, false, "findIndex", func(args []vm.Value) (vm.Value, error) {
		thisArray := vmInstance.GetThis()
		ta, err := validateTypedArray(thisArray, "%TypedArray%.prototype.findIndex")
		if err != nil {
			return vm.Undefined, err
		}

		if len(args) == 0 || !args[0].IsCallable() {
			return vm.Undefined, vmInstance.NewTypeError("%TypedArray%.prototype.findIndex callback is not a function")
		}

		callback := args[0]
		var thisArg vm.Value
		if len(args) >= 2 {
			thisArg = args[1]
		} else {
			thisArg = vm.Undefined
		}

		length := ta.GetLength()
		for i := 0; i < length; i++ {
			elem := ta.GetElement(i)
			result, err := vmInstance.CallArgs3(callback, thisArg, elem, vm.Number(float64(i)), thisArray)
			if err != nil {
				return vm.Undefined, err
			}
			if !result.IsFalsey() {
				return vm.Number(float64(i)), nil
			}
		}

		return vm.Number(-1), nil
	}))

	// filter(callback, thisArg?) - returns new array with elements where callback returns true
	proto.SetOwnNonEnumerable("filter", vm.NewNativeFunction(1, false, "filter", func(args []vm.Value) (vm.Value, error) {
		thisArray := vmInstance.GetThis()
		ta, err := validateTypedArray(thisArray, "%TypedArray%.prototype.filter")
		if err != nil {
			return vm.Undefined, err
		}

		if len(args) == 0 || !args[0].IsCallable() {
			return vm.Undefined, vmInstance.NewTypeError("%TypedArray%.prototype.filter callback is not a function")
		}

		callback := args[0]
		var thisArg vm.Value
		if len(args) >= 2 {
			thisArg = args[1]
		} else {
			thisArg = vm.Undefined
		}

		length := ta.GetLength()
		kept := make([]vm.Value, 0)

		for i := 0; i < length; i++ {
			elem := ta.GetElement(i)
			result, err := vmInstance.CallArgs3(callback, thisArg, elem, vm.Number(float64(i)), thisArray)
			if err != nil {
				return vm.Undefined, err
			}
			if !result.IsFalsey() {
				kept = append(kept, elem)
			}
		}

		// Step 10: TypedArraySpeciesCreate
		return finishNative(typedArraySpeciesCreate(thisArray, ta.GetElementType(), kept))
	}))

	// map(callback, thisArg?) - returns new array with mapped elements
	proto.SetOwnNonEnumerable("map", vm.NewNativeFunction(1, false, "map", func(args []vm.Value) (vm.Value, error) {
		thisArray := vmInstance.GetThis()
		ta, err := validateTypedArray(thisArray, "%TypedArray%.prototype.map")
		if err != nil {
			return vm.Undefined, err
		}

		if len(args) == 0 || !args[0].IsCallable() {
			return vm.Undefined, vmInstance.NewTypeError("%TypedArray%.prototype.map callback is not a function")
		}

		callback := args[0]
		var thisArg vm.Value
		if len(args) >= 2 {
			thisArg = args[1]
		} else {
			thisArg = vm.Undefined
		}

		length := ta.GetLength()
		// Step 5: TypedArraySpeciesCreate(O, «len») before any callback.
		newTA, result, err := typedArraySpeciesCreateLen(vmInstance, thisArray, length)
		if err != nil {
			return finishNative(vm.Undefined, err)
		}
		for i := 0; i < length; i++ {
			elem := ta.GetElement(i)
			mappedValue, err := vmInstance.CallArgs3(callback, thisArg, elem, vm.Number(float64(i)), thisArray)
			if err != nil {
				return vm.Undefined, err
			}
			if err := vmInstance.TypedArraySetElement(newTA, float64(i), mappedValue); err != nil {
				return finishNative(vm.Undefined, err)
			}
		}
		return result, nil
	}))

	// reduce(callback, initialValue?) - reduces array to single value
	proto.SetOwnNonEnumerable("reduce", vm.NewNativeFunction(1, false, "reduce", func(args []vm.Value) (vm.Value, error) {
		thisArray := vmInstance.GetThis()
		ta, err := validateTypedArray(thisArray, "%TypedArray%.prototype.reduce")
		if err != nil {
			return vm.Undefined, err
		}

		if len(args) == 0 || !args[0].IsCallable() {
			return vm.Undefined, vmInstance.NewTypeError("%TypedArray%.prototype.reduce callback is not a function")
		}

		callback := args[0]
		length := ta.GetLength()
		var accumulator vm.Value
		startIndex := 0

		if len(args) > 1 {
			accumulator = args[1]
		} else {
			if length == 0 {
				return vm.Undefined, vmInstance.NewTypeError("Reduce of empty TypedArray with no initial value")
			}
			accumulator = ta.GetElement(0)
			startIndex = 1
		}

		for i := startIndex; i < length; i++ {
			elem := ta.GetElement(i)
			result, err := vmInstance.CallArgs4(callback, vm.Undefined, accumulator, elem, vm.Number(float64(i)), thisArray)
			if err != nil {
				return vm.Undefined, err
			}
			accumulator = result
		}

		return accumulator, nil
	}))

	// reduceRight(callback, initialValue?) - reduces array from right to single value
	proto.SetOwnNonEnumerable("reduceRight", vm.NewNativeFunction(1, false, "reduceRight", func(args []vm.Value) (vm.Value, error) {
		thisArray := vmInstance.GetThis()
		ta, err := validateTypedArray(thisArray, "%TypedArray%.prototype.reduceRight")
		if err != nil {
			return vm.Undefined, err
		}

		if len(args) == 0 || !args[0].IsCallable() {
			return vm.Undefined, vmInstance.NewTypeError("%TypedArray%.prototype.reduceRight callback is not a function")
		}

		callback := args[0]
		length := ta.GetLength()
		var accumulator vm.Value
		startIndex := length - 1

		if len(args) > 1 {
			accumulator = args[1]
		} else {
			if length == 0 {
				return vm.Undefined, vmInstance.NewTypeError("Reduce of empty TypedArray with no initial value")
			}
			accumulator = ta.GetElement(length - 1)
			startIndex = length - 2
		}

		for i := startIndex; i >= 0; i-- {
			elem := ta.GetElement(i)
			result, err := vmInstance.CallArgs4(callback, vm.Undefined, accumulator, elem, vm.Number(float64(i)), thisArray)
			if err != nil {
				return vm.Undefined, err
			}
			accumulator = result
		}

		return accumulator, nil
	}))

	// copyWithin(target, start, end?) - copies part of array to another location
	proto.SetOwnNonEnumerable("copyWithin", vm.NewNativeFunction(2, false, "copyWithin", func(args []vm.Value) (vm.Value, error) {
		thisArray := vmInstance.GetThis()
		ta, err := validateTypedArray(thisArray, "%TypedArray%.prototype.copyWithin")
		if err != nil {
			return vm.Undefined, err
		}

		length := ta.GetLength()
		if len(args) == 0 {
			return thisArray, nil
		}

		// Convert all arguments to integers first (per ECMAScript spec)
		// This ensures Symbol arguments throw before any early returns
		target, err := toIntegerOrInfinity(args[0])
		if err != nil {
			if err == ErrVMUnwinding {
				return vm.Undefined, nil
			}
			return vm.Undefined, err
		}

		start := 0
		if len(args) > 1 {
			start, err = toIntegerOrInfinity(args[1])
			if err != nil {
				if err == ErrVMUnwinding {
					return vm.Undefined, nil
				}
				return vm.Undefined, err
			}
		}

		end := length
		if len(args) > 2 && !args[2].IsUndefined() {
			end, err = toIntegerOrInfinity(args[2])
			if err != nil {
				if err == ErrVMUnwinding {
					return vm.Undefined, nil
				}
				return vm.Undefined, err
			}
		}

		// Now do bounds adjustments. Per spec (23.2.3.6), target/start/end are
		// each independently clamped to [0, length] - negative values count
		// back from length (floored at 0), non-negative values are capped at
		// length (a huge or out-of-range argument must not escape the slice).
		if target < 0 {
			target = length + target
			if target < 0 {
				target = 0
			}
		} else if target > length {
			target = length
		}

		if start < 0 {
			start = length + start
			if start < 0 {
				start = 0
			}
		} else if start > length {
			start = length
		}

		if end < 0 {
			end = length + end
			if end < 0 {
				end = 0
			}
		} else if end > length {
			end = length
		}

		count := end - start
		if target+count > length {
			count = length - target
		}
		if count < 0 {
			count = 0
		}

		// Step 17: the coercions may have detached or shrunk the buffer;
		// re-check, then move bytes within the current byte limit only
		// (memmove direction as the spec's byte loop).
		if count > 0 {
			if ta.IsOutOfBounds() {
				return vm.Undefined, vmInstance.NewTypeError("Cannot perform %TypedArray%.prototype.copyWithin on a detached or out-of-bounds TypedArray")
			}
			es := ta.GetBytesPerElement()
			byteOffset := ta.GetByteOffset()
			curLen := ta.GetLength()
			// count = min(count, len - startIndex, len - targetIndex)
			if c := curLen - start; count > c {
				count = c
			}
			if c := curLen - target; count > c {
				count = c
			}
			if count < 0 {
				count = 0
			}
			limit := curLen*es + byteOffset
			to := target*es + byteOffset
			from := start*es + byteOffset
			countBytes := count * es
			data := ta.GetBufferData().GetData()
			dir := 1
			if from < to && to < from+countBytes {
				dir = -1
				from += countBytes - 1
				to += countBytes - 1
			}
			for ; countBytes > 0; countBytes-- {
				if from >= limit || to >= limit {
					break
				}
				data[to] = data[from]
				from += dir
				to += dir
			}
		}

		return thisArray, nil
	}))

	// fill(value, start?, end?) - fills array with value
	proto.SetOwnNonEnumerable("fill", vm.NewNativeFunction(1, false, "fill", func(args []vm.Value) (vm.Value, error) {
		thisArray := vmInstance.GetThis()
		ta, err := validateTypedArray(thisArray, "%TypedArray%.prototype.fill")
		if err != nil {
			return vm.Undefined, err
		}

		// Per spec, value is converted (ToBigInt or ToNumber, per O's content
		// type) before start/end - unconditionally, even when the argument
		// is omitted (ToBigInt(undefined) throws) - and that conversion can
		// run a user-defined valueOf()/toString() that detaches the buffer,
		// which the out-of-bounds check below must then catch.
		length := ta.GetLength()
		var rawValue vm.Value = vm.Undefined
		if len(args) > 0 {
			rawValue = args[0]
		}
		value, err := convertFillValue(ta, rawValue)
		if err != nil {
			if err == ErrVMUnwinding {
				return vm.Undefined, nil
			}
			return vm.Undefined, err
		}
		// len is the length before any coercion (step 3); start/end are
		// relative to it, then clamped to the possibly-shrunk current
		// length once bounds are re-checked (steps 12-14).
		start, end := 0, length
		if len(args) > 1 {
			rel, err := toIntegerOrInfinityFloat(vmInstance, args[1])
			if err != nil {
				return finishNative(vm.Undefined, err)
			}
			start = clampRelativeIndexF(rel, length)
		}
		if len(args) > 2 && !args[2].IsUndefined() {
			rel, err := toIntegerOrInfinityFloat(vmInstance, args[2])
			if err != nil {
				return finishNative(vm.Undefined, err)
			}
			end = clampRelativeIndexF(rel, length)
		}
		if ta.IsOutOfBounds() {
			return vm.Undefined, vmInstance.NewTypeError("Cannot perform %TypedArray%.prototype.fill on a detached or out-of-bounds TypedArray")
		}
		if l := ta.GetLength(); end > l {
			end = l
		}

		for i := start; i < end; i++ {
			if err := pollCancelled(vmInstance, i); err != nil {
				return vm.Undefined, err
			}
			ta.SetElement(i, value)
		}
		return thisArray, nil
	}))

	// entries() - returns iterator of [index, value] pairs
	proto.SetOwnNonEnumerable("entries", vm.NewNativeFunction(0, false, "entries", func(args []vm.Value) (vm.Value, error) {
		thisArray := vmInstance.GetThis()
		if _, err := validateTypedArray(thisArray, "%TypedArray%.prototype.entries"); err != nil {
			return vm.Undefined, err
		}
		return createTypedArrayIterator(vmInstance, thisArray, typedArrayIterEntries), nil
	}))

	// keys() - returns iterator of indices
	proto.SetOwnNonEnumerable("keys", vm.NewNativeFunction(0, false, "keys", func(args []vm.Value) (vm.Value, error) {
		thisArray := vmInstance.GetThis()
		if _, err := validateTypedArray(thisArray, "%TypedArray%.prototype.keys"); err != nil {
			return vm.Undefined, err
		}
		return createTypedArrayIterator(vmInstance, thisArray, typedArrayIterKeys), nil
	}))

	// values() - returns iterator of values
	proto.SetOwnNonEnumerable("values", vm.NewNativeFunction(0, false, "values", func(args []vm.Value) (vm.Value, error) {
		thisArray := vmInstance.GetThis()
		if _, err := validateTypedArray(thisArray, "%TypedArray%.prototype.values"); err != nil {
			return vm.Undefined, err
		}
		return createTypedArrayIterator(vmInstance, thisArray, typedArrayIterValues), nil
	}))

	// toLocaleString() - joins elements using toLocaleString
	proto.SetOwnNonEnumerable("toLocaleString", vm.NewNativeFunction(0, false, "toLocaleString", func(args []vm.Value) (vm.Value, error) {
		thisArray := vmInstance.GetThis()
		ta, err := validateTypedArray(thisArray, "%TypedArray%.prototype.toLocaleString")
		if err != nil {
			return vm.Undefined, err
		}
		return localeStringOfElements(vmInstance, ta.GetLength(), func(i int) (vm.Value, error) {
			return ta.GetElement(i), nil
		}, intlArg(args, 0), intlArg(args, 1))
	}))

	// sort(compareFn?) - sorts array in place
	proto.SetOwnNonEnumerable("sort", vm.NewNativeFunction(1, false, "sort", func(args []vm.Value) (vm.Value, error) {
		return finishNative(typedArraySort(vmInstance, vmInstance.GetThis(), args, false))
	}))

	// set(source, offset?) - copies elements from source
	proto.SetOwnNonEnumerable("set", vm.NewNativeFunction(1, false, "set", func(args []vm.Value) (vm.Value, error) {
		return finishNative(typedArrayPrototypeSet(vmInstance, vmInstance.GetThis(), args))
	}))

	// subarray(begin?, end?) - returns a new view into the same buffer
	proto.SetOwnNonEnumerable("subarray", vm.NewNativeFunction(2, false, "subarray", func(args []vm.Value) (vm.Value, error) {
		return finishNative(typedArraySubarray(vmInstance, vmInstance.GetThis(), args))
	}))

	// slice(begin?, end?) - returns a new array with copied elements
	proto.SetOwnNonEnumerable("slice", vm.NewNativeFunction(2, false, "slice", func(args []vm.Value) (vm.Value, error) {
		// %TypedArray%.prototype.slice (23.2.3.27).
		thisArray := vmInstance.GetThis()
		ta, err := validateTypedArray(thisArray, "%TypedArray%.prototype.slice")
		if err != nil {
			return vm.Undefined, err
		}
		srcLen := ta.GetLength()
		start, end := 0, srcLen
		if len(args) > 0 {
			rel, err := toIntegerOrInfinity(args[0])
			if err != nil {
				return finishNative(vm.Undefined, err)
			}
			start = clampRelativeIndex(rel, srcLen)
		}
		if len(args) > 1 && !args[1].IsUndefined() {
			rel, err := toIntegerOrInfinity(args[1])
			if err != nil {
				return finishNative(vm.Undefined, err)
			}
			end = clampRelativeIndex(rel, srcLen)
		}
		count := end - start
		if count < 0 {
			count = 0
		}
		newTA, result, err := typedArraySpeciesCreateLen(vmInstance, thisArray, count)
		if err != nil {
			return finishNative(vm.Undefined, err)
		}
		if count > 0 {
			// The coercions and the species constructor may have detached
			// or resized O's buffer.
			if ta.IsOutOfBounds() {
				return vm.Undefined, vmInstance.NewTypeError("%TypedArray%.prototype.slice called on a detached or out-of-bounds TypedArray")
			}
			if l := ta.GetLength(); end > l {
				end = l
			}
			count = end - start
			if count < 0 {
				count = 0
			}
			if ta.GetElementType() == newTA.GetElementType() {
				// Same element type: copy bytes (preserves NaN payloads).
				es := ta.GetBytesPerElement()
				src := ta.GetBufferData().GetData()
				dst := newTA.GetBufferData().GetData()
				srcByte := ta.GetByteOffset() + start*es
				dstByte := newTA.GetByteOffset()
				n := count * es
				if lim := len(dst) - dstByte; n > lim {
					n = lim
				}
				// Byte-by-byte, ascending, as the spec does: the species
				// result may share O's buffer and overlap the source.
				for i := 0; i < n; i++ {
					dst[dstByte+i] = src[srcByte+i]
				}
			} else {
				for k, n := start, 0; k < end; k, n = k+1, n+1 {
					if err := vmInstance.TypedArraySetElement(newTA, float64(n), ta.GetElement(k)); err != nil {
						return finishNative(vm.Undefined, err)
					}
				}
			}
		}
		return result, nil
	}))

	// findLast(callback, thisArg?) - returns last element where callback returns true
	proto.SetOwnNonEnumerable("findLast", vm.NewNativeFunction(1, false, "findLast", func(args []vm.Value) (vm.Value, error) {
		thisArray := vmInstance.GetThis()
		ta, err := validateTypedArray(thisArray, "%TypedArray%.prototype.findLast")
		if err != nil {
			return vm.Undefined, err
		}

		if len(args) == 0 || !args[0].IsCallable() {
			return vm.Undefined, vmInstance.NewTypeError("%TypedArray%.prototype.findLast callback is not a function")
		}

		callback := args[0]
		var thisArg vm.Value
		if len(args) >= 2 {
			thisArg = args[1]
		} else {
			thisArg = vm.Undefined
		}

		length := ta.GetLength()
		for i := length - 1; i >= 0; i-- {
			elem := ta.GetElement(i)
			result, err := vmInstance.CallArgs3(callback, thisArg, elem, vm.Number(float64(i)), thisArray)
			if err != nil {
				return vm.Undefined, err
			}
			if !result.IsFalsey() {
				return elem, nil
			}
		}

		return vm.Undefined, nil
	}))

	// findLastIndex(callback, thisArg?) - returns last index where callback returns true
	proto.SetOwnNonEnumerable("findLastIndex", vm.NewNativeFunction(1, false, "findLastIndex", func(args []vm.Value) (vm.Value, error) {
		thisArray := vmInstance.GetThis()
		ta, err := validateTypedArray(thisArray, "%TypedArray%.prototype.findLastIndex")
		if err != nil {
			return vm.Undefined, err
		}

		if len(args) == 0 || !args[0].IsCallable() {
			return vm.Undefined, vmInstance.NewTypeError("%TypedArray%.prototype.findLastIndex callback is not a function")
		}

		callback := args[0]
		var thisArg vm.Value
		if len(args) >= 2 {
			thisArg = args[1]
		} else {
			thisArg = vm.Undefined
		}

		length := ta.GetLength()
		for i := length - 1; i >= 0; i-- {
			elem := ta.GetElement(i)
			result, err := vmInstance.CallArgs3(callback, thisArg, elem, vm.Number(float64(i)), thisArray)
			if err != nil {
				return vm.Undefined, err
			}
			if !result.IsFalsey() {
				return vm.Number(float64(i)), nil
			}
		}

		return vm.Number(-1), nil
	}))

	// toReversed() - returns new array with elements in reverse order (ES2023)
	proto.SetOwnNonEnumerable("toReversed", vm.NewNativeFunction(0, false, "toReversed", func(args []vm.Value) (vm.Value, error) {
		thisArray := vmInstance.GetThis()
		ta, err := validateTypedArray(thisArray, "%TypedArray%.prototype.toReversed")
		if err != nil {
			return vm.Undefined, err
		}

		length := ta.GetLength()
		newArray := vm.NewTypedArray(ta.GetElementType(), length, 0, 0)
		if newTA := newArray.AsTypedArray(); newTA != nil {
			for i := 0; i < length; i++ {
				newTA.SetElement(i, ta.GetElement(length-1-i))
			}
		}

		return newArray, nil
	}))

	// toSorted(compareFn?) - returns new sorted array (ES2023)
	proto.SetOwnNonEnumerable("toSorted", vm.NewNativeFunction(1, false, "toSorted", func(args []vm.Value) (vm.Value, error) {
		return finishNative(typedArraySort(vmInstance, vmInstance.GetThis(), args, true))
	}))

	// with(index, value) - returns new array with one element replaced (ES2023)
	proto.SetOwnNonEnumerable("with", vm.NewNativeFunction(2, false, "with", func(args []vm.Value) (vm.Value, error) {
		thisArray := vmInstance.GetThis()
		ta, err := validateTypedArray(thisArray, "%TypedArray%.prototype.with")
		if err != nil {
			return vm.Undefined, err
		}
		return finishNative(typedArrayWith(vmInstance, thisArray, ta, args))
	}))
}
