package builtins

import (
	"math"
	"strconv"

	"github.com/nooga/paserati/pkg/vm"
)

// isPendingException reports whether err means "a user-visible exception is
// already propagating" - either sentinel used by the VM-aware helpers. A
// native that sees it returns (Undefined, nil) so the exception keeps
// unwinding instead of being replaced.
func isPendingException(err error) bool {
	return err == ErrVMUnwinding || err == vm.ErrPendingException
}

// finishNative turns a helper error into a native function's return.
func finishNative(v vm.Value, err error) (vm.Value, error) {
	if err != nil {
		if isPendingException(err) {
			return vm.Undefined, nil
		}
		return vm.Undefined, err
	}
	return v, nil
}

// typedArraySetIndex is Set(O, ! ToString(index), value, true) on a typed
// array, i.e. TypedArraySetElement: observable ToNumber/ToBigInt first, then
// a write only if index is still valid.
func typedArraySetIndex(vmi *vm.VM, ta *vm.TypedArrayObject, index int, value vm.Value) error {
	return vmi.TypedArraySetElement(ta, float64(index), value)
}

// iterableToList is IteratorToList(GetIteratorFromMethod(obj, method)).
func iterableToList(vmi *vm.VM, obj vm.Value, method vm.Value) ([]vm.Value, error) {
	if vmi.IsPristineArrayIteration(obj) {
		arr := obj.AsArray()
		vals := make([]vm.Value, arr.Length())
		for i := range vals {
			vals[i] = arr.Get(i)
		}
		return vals, nil
	}
	iter, err := vmi.Call(method, obj, nil)
	if err != nil {
		return nil, err
	}
	if !isObjectValue(iter) {
		return nil, vmi.NewTypeError("Result of the Symbol.iterator method is not an object")
	}
	rec, err := getIteratorDirect(vmi, iter)
	if err != nil {
		return nil, err
	}
	var vals []vm.Value
	for {
		v, done, err := iteratorStepValue(vmi, rec)
		if err != nil {
			return nil, err
		}
		if done {
			return vals, nil
		}
		vals = append(vals, v)
	}
}

// getIteratorMethod is GetMethod(obj, @@iterator).
func getIteratorMethod(vmi *vm.VM, obj vm.Value) (vm.Value, error) {
	method, err := vmi.ReflectGetSymbolProperty(obj, SymbolIterator)
	if err != nil {
		return vm.Undefined, err
	}
	if method.IsUndefined() || method.Type() == vm.TypeNull {
		return vm.Undefined, nil
	}
	if !method.IsCallable() {
		return vm.Undefined, vmi.NewTypeError("Symbol.iterator is not a function")
	}
	return method, nil
}

// NumericTypedArrayCtorBody returns the native constructor function body
// shared by every numeric/BigInt %TypedArray% subclass: 23.2.5.1
// TypedArray(...args).
func NumericTypedArrayCtorBody(vmInstance *vm.VM, ek TypedArrayElementKind) func(args []vm.Value) (vm.Value, error) {
	return func(args []vm.Value) (vm.Value, error) {
		return finishNative(typedArrayConstruct(vmInstance, ek, args))
	}
}

func typedArrayConstruct(vmi *vm.VM, ek TypedArrayElementKind, args []vm.Value) (vm.Value, error) {
	kind := ek.Kind
	elementSize := ek.ElementSize
	protoName := typedArrayIntrinsicProtoName(kind)

	// Step 1: NewTarget undefined check, before any argument processing.
	if err := TypedArrayRequireNewTarget(vmi); err != nil {
		return vm.Undefined, err
	}
	first := vm.Undefined
	if len(args) > 0 {
		first = args[0]
	}

	// Step 4 (first argument not an Object): ToIndex(firstArgument), then
	// AllocateTypedArray - whose prototype lookup runs after ToIndex.
	if !isObjectValue(first) {
		l := 0
		if len(args) > 0 {
			var err error
			l, err = TypedArrayToIndex(vmi, first)
			if err != nil {
				return vm.Undefined, err
			}
		}
		proto, err := TypedArrayGPFC(vmi, protoName)
		if err != nil {
			return vm.Undefined, err
		}
		if l*elementSize > maxTypedArrayByteLength {
			return vm.Undefined, vmi.NewRangeError("Invalid typed array length: " + strconv.Itoa(l))
		}
		return applyGPFCPrototype(vm.NewTypedArray(kind, l, 0, 0), proto), nil
	}

	// Step 3a: AllocateTypedArray(constructorName, NewTarget, proto) - the
	// prototype lookup happens before the argument is inspected further.
	proto, err := TypedArrayGPFC(vmi, protoName)
	if err != nil {
		return vm.Undefined, err
	}

	if buf := first.AsArrayBuffer(); buf != nil {
		off, ln, err := computeBufferViewOffsetLength(vmi, buf, args, elementSize)
		if err != nil {
			return vm.Undefined, err
		}
		return applyGPFCPrototype(vm.NewTypedArray(kind, buf, off, ln), proto), nil
	}
	if sab := first.AsSharedArrayBuffer(); sab != nil {
		off, ln, err := computeSharedBufferViewOffsetLength(vmi, sab, args, elementSize)
		if err != nil {
			return vm.Undefined, err
		}
		return applyGPFCPrototype(vm.NewTypedArray(kind, sab, off, ln), proto), nil
	}
	if src := first.AsTypedArray(); src != nil {
		// InitializeTypedArrayFromTypedArray (23.2.5.1.2).
		if src.IsOutOfBounds() {
			return vm.Undefined, vmi.NewTypeError("Cannot perform Construct on a detached or out-of-bounds TypedArray")
		}
		n := src.GetLength()
		if src.GetElementType().IsBigInt() != ek.IsBigInt {
			return vm.Undefined, vmi.NewTypeError("Cannot mix BigInt and other types, use explicit conversions")
		}
		out := vm.NewTypedArray(kind, n, 0, 0)
		dst := out.AsTypedArray()
		for i := 0; i < n; i++ {
			dst.SetElement(i, src.GetElement(i))
		}
		return applyGPFCPrototype(out, proto), nil
	}

	// Step 3d: an iterable (GetMethod(@@iterator) not undefined) goes
	// through InitializeTypedArrayFromList, anything else through
	// InitializeTypedArrayFromArrayLike.
	method, err := getIteratorMethod(vmi, first)
	if err != nil {
		return vm.Undefined, err
	}
	if !method.IsUndefined() {
		vals, err := iterableToList(vmi, first, method)
		if err != nil {
			return vm.Undefined, err
		}
		if len(vals)*elementSize > maxTypedArrayByteLength {
			return vm.Undefined, vmi.NewRangeError("Invalid typed array length")
		}
		out := applyGPFCPrototype(vm.NewTypedArray(kind, len(vals), 0, 0), proto)
		ta := out.AsTypedArray()
		for i, v := range vals {
			if err := typedArraySetIndex(vmi, ta, i, v); err != nil {
				return vm.Undefined, err
			}
		}
		return out, nil
	}

	n, err := arrayLikeLength(vmi, first)
	if err != nil {
		return vm.Undefined, err
	}
	if n*elementSize > maxTypedArrayByteLength {
		return vm.Undefined, vmi.NewRangeError("Invalid typed array length")
	}
	out := applyGPFCPrototype(vm.NewTypedArray(kind, n, 0, 0), proto)
	ta := out.AsTypedArray()
	for i := 0; i < n; i++ {
		v, err := vmi.GetProperty(first, strconv.Itoa(i))
		if err != nil {
			return vm.Undefined, err
		}
		if err := typedArraySetIndex(vmi, ta, i, v); err != nil {
			return vm.Undefined, err
		}
	}
	return out, nil
}

// maxTypedArrayByteLength caps a single typed array allocation; beyond it
// AllocateArrayBuffer's CreateByteDataBlock fails with a RangeError.
const maxTypedArrayByteLength = 1 << 32

// typedArrayCreateFromConstructor is TypedArrayCreateFromConstructor
// (23.2.4.2): Construct(C, args), ValidateTypedArray on the result, and for a
// single length argument a check that the result is at least that long.
func typedArrayCreateFromConstructor(vmi *vm.VM, ctor vm.Value, args []vm.Value) (*vm.TypedArrayObject, vm.Value, error) {
	newObj, err := vmi.Construct(ctor, args)
	if err != nil {
		return nil, vm.Undefined, err
	}
	ta := newObj.AsTypedArray()
	if ta == nil {
		return nil, vm.Undefined, vmi.NewTypeError("constructor did not return a TypedArray")
	}
	if ta.IsOutOfBounds() {
		return nil, vm.Undefined, vmi.NewTypeError("constructor returned a detached or out-of-bounds TypedArray")
	}
	if len(args) == 1 && args[0].IsNumber() {
		if float64(ta.GetLength()) < args[0].ToFloat() {
			return nil, vm.Undefined, vmi.NewTypeError("constructor returned a TypedArray that is too short")
		}
	}
	return ta, newObj, nil
}

// typedArrayFrom is %TypedArray%.from(source [, mapfn [, thisArg]])
// (23.2.2.1).
func typedArrayFrom(vmi *vm.VM, args []vm.Value) (vm.Value, error) {
	c := vmi.GetThis()
	if !vmi.IsConstructor(c) {
		return vm.Undefined, vmi.NewTypeError("TypedArray.from: this is not a constructor")
	}
	source, mapfn, thisArg := vm.Undefined, vm.Undefined, vm.Undefined
	if len(args) > 0 {
		source = args[0]
	}
	if len(args) > 1 {
		mapfn = args[1]
	}
	if len(args) > 2 {
		thisArg = args[2]
	}
	mapping := !mapfn.IsUndefined()
	if mapping && !mapfn.IsCallable() {
		return vm.Undefined, vmi.NewTypeError("TypedArray.from: mapper is not a function")
	}
	if source.IsUndefined() || source.Type() == vm.TypeNull {
		return vm.Undefined, vmi.NewTypeError("Cannot convert undefined or null to object")
	}
	mapValue := func(v vm.Value, k int) (vm.Value, error) {
		if !mapping {
			return v, nil
		}
		return vmi.Call(mapfn, thisArg, []vm.Value{v, vm.NumberValue(float64(k))})
	}

	method, err := getIteratorMethod(vmi, source)
	if err != nil {
		return vm.Undefined, err
	}
	if !method.IsUndefined() {
		vals, err := iterableToList(vmi, source, method)
		if err != nil {
			return vm.Undefined, err
		}
		ta, out, err := typedArrayCreateFromConstructor(vmi, c, []vm.Value{vm.NumberValue(float64(len(vals)))})
		if err != nil {
			return vm.Undefined, err
		}
		for k, v := range vals {
			mv, err := mapValue(v, k)
			if err != nil {
				return vm.Undefined, err
			}
			if err := typedArraySetIndex(vmi, ta, k, mv); err != nil {
				return vm.Undefined, err
			}
		}
		return out, nil
	}

	arrayLike, err := vmi.ToObject(source)
	if err != nil {
		return vm.Undefined, err
	}
	n, err := arrayLikeLength(vmi, arrayLike)
	if err != nil {
		return vm.Undefined, err
	}
	ta, out, err := typedArrayCreateFromConstructor(vmi, c, []vm.Value{vm.NumberValue(float64(n))})
	if err != nil {
		return vm.Undefined, err
	}
	for k := 0; k < n; k++ {
		v, err := vmi.GetProperty(arrayLike, strconv.Itoa(k))
		if err != nil {
			return vm.Undefined, err
		}
		mv, err := mapValue(v, k)
		if err != nil {
			return vm.Undefined, err
		}
		if err := typedArraySetIndex(vmi, ta, k, mv); err != nil {
			return vm.Undefined, err
		}
	}
	return out, nil
}

// typedArrayOf is %TypedArray%.of(...items) (23.2.2.2).
func typedArrayOf(vmi *vm.VM, args []vm.Value) (vm.Value, error) {
	c := vmi.GetThis()
	if !vmi.IsConstructor(c) {
		return vm.Undefined, vmi.NewTypeError("TypedArray.of: this is not a constructor")
	}
	ta, out, err := typedArrayCreateFromConstructor(vmi, c, []vm.Value{vm.NumberValue(float64(len(args)))})
	if err != nil {
		return vm.Undefined, err
	}
	for k, v := range args {
		if err := typedArraySetIndex(vmi, ta, k, v); err != nil {
			return vm.Undefined, err
		}
	}
	return out, nil
}

// typedArraySpeciesConstructor is SpeciesConstructor(exemplar, default)
// for a typed array exemplar. isDefault reports that the intrinsic
// constructor for the exemplar's element type should be used (constructor
// or @@species undefined/null).
func typedArraySpeciesConstructor(vmi *vm.VM, exemplar vm.Value) (ctor vm.Value, isDefault bool, err error) {
	c, err := vmi.GetProperty(exemplar, "constructor")
	if err != nil {
		return vm.Undefined, false, err
	}
	if c.IsUndefined() {
		return vm.Undefined, true, nil
	}
	if !isObjectValue(c) {
		return vm.Undefined, false, vmi.NewTypeError("object.constructor is not an object")
	}
	s, _, err := vmi.GetSymbolPropertyWithGetter(c, vmi.SymbolSpecies)
	if err != nil {
		return vm.Undefined, false, err
	}
	if s.Type() == 0 || s.IsUndefined() || s.Type() == vm.TypeNull {
		return vm.Undefined, true, nil
	}
	if !vmi.IsConstructor(s) {
		return vm.Undefined, false, vmi.NewTypeError("object.constructor[Symbol.species] is not a constructor")
	}
	return s, false, nil
}

// typedArraySpeciesCreateLen is TypedArraySpeciesCreate(exemplar, «n»)
// (23.2.4.1): the species constructor's result must be a valid typed array
// of at least n elements with the exemplar's content type.
func typedArraySpeciesCreateLen(vmi *vm.VM, exemplar vm.Value, n int) (*vm.TypedArrayObject, vm.Value, error) {
	src := exemplar.AsTypedArray()
	ctor, isDefault, err := typedArraySpeciesConstructor(vmi, exemplar)
	if err != nil {
		return nil, vm.Undefined, err
	}
	if isDefault {
		out := vm.NewTypedArray(src.GetElementType(), n, 0, 0)
		return out.AsTypedArray(), out, nil
	}
	ta, out, err := typedArrayCreateFromConstructor(vmi, ctor, []vm.Value{vm.NumberValue(float64(n))})
	if err != nil {
		return nil, vm.Undefined, err
	}
	if ta.GetElementType().IsBigInt() != src.GetElementType().IsBigInt() {
		return nil, vm.Undefined, vmi.NewTypeError("TypedArray species constructor returned an array with a different content type")
	}
	return ta, out, nil
}

// clampRelativeIndex resolves a relative index (negative counts from the
// end) against length and clamps it to [0, length].
func clampRelativeIndex(rel, length int) int {
	if rel < 0 {
		rel += length
		if rel < 0 {
			return 0
		}
		return rel
	}
	if rel > length {
		return length
	}
	return rel
}

// typedArrayIterKind selects what a typed array iterator yields.
type typedArrayIterKind int

const (
	typedArrayIterValues typedArrayIterKind = iota
	typedArrayIterKeys
	typedArrayIterEntries
)

// createTypedArrayIterator is CreateArrayIterator(O, kind) for a typed
// array: an %ArrayIteratorPrototype% object whose next() re-reads the
// typed array's length on every step, throws a TypeError once the array is
// out of bounds (detached or shrunk past its view), and stays exhausted
// after it first reports done.
func createTypedArrayIterator(vmi *vm.VM, taVal vm.Value, kind typedArrayIterKind) vm.Value {
	ta := taVal.AsTypedArray()
	iterator := vm.NewObject(vmi.ArrayIteratorPrototype).AsPlainObject()
	iteratorVal := vm.NewValueFromPlainObject(iterator)
	index := 0
	exhausted := false
	iterator.SetOwnNonEnumerable("next", vm.NewNativeFunction(0, false, "next", func(args []vm.Value) (vm.Value, error) {
		if exhausted {
			return createIterResultObject(vmi, vm.Undefined, true), nil
		}
		if ta.IsOutOfBounds() {
			return vm.Undefined, vmi.NewTypeError("Cannot iterate a detached or out-of-bounds TypedArray")
		}
		if index >= ta.GetLength() {
			exhausted = true
			return createIterResultObject(vmi, vm.Undefined, true), nil
		}
		i := index
		index++
		switch kind {
		case typedArrayIterKeys:
			return createIterResultObject(vmi, vm.NumberValue(float64(i)), false), nil
		case typedArrayIterEntries:
			pair := vm.NewArray()
			pair.AsArray().Append(vm.NumberValue(float64(i)))
			pair.AsArray().Append(ta.GetElement(i))
			return createIterResultObject(vmi, pair, false), nil
		default:
			return createIterResultObject(vmi, ta.GetElement(i), false), nil
		}
	}))
	iterSelf := vm.NewNativeFunction(0, false, "[Symbol.iterator]", func(args []vm.Value) (vm.Value, error) {
		return iteratorVal, nil
	})
	w, e, c := true, false, true
	iterator.DefineOwnPropertyByKey(vm.NewSymbolKey(SymbolIterator), iterSelf, &w, &e, &c)
	return iteratorVal
}

// typedArrayPrototypeSet is %TypedArray%.prototype.set(source [, offset])
// (23.2.3.26).
func typedArrayPrototypeSet(vmi *vm.VM, thisVal vm.Value, args []vm.Value) (vm.Value, error) {
	target := thisVal.AsTypedArray()
	if target == nil {
		return vm.Undefined, vmi.NewTypeError("%TypedArray%.prototype.set called on non-TypedArray object")
	}
	source, offsetArg := vm.Undefined, vm.Undefined
	if len(args) > 0 {
		source = args[0]
	}
	if len(args) > 1 {
		offsetArg = args[1]
	}
	off, err := toIntegerOrInfinityFloat(vmi, offsetArg)
	if err != nil {
		return vm.Undefined, err
	}
	if off < 0 {
		return vm.Undefined, vmi.NewRangeError("offset is out of bounds")
	}
	if off > math.MaxInt32 {
		off = math.MaxInt32 // +Infinity: any source then exceeds the target
	}
	targetOffset := int(off)

	if src := source.AsTypedArray(); src != nil {
		// SetTypedArrayFromTypedArray (23.2.3.26.1).
		if target.IsOutOfBounds() {
			return vm.Undefined, vmi.NewTypeError("Cannot perform %TypedArray%.prototype.set on a detached or out-of-bounds TypedArray")
		}
		targetLength := target.GetLength()
		if src.IsOutOfBounds() {
			return vm.Undefined, vmi.NewTypeError("Cannot perform %TypedArray%.prototype.set with a detached or out-of-bounds source")
		}
		srcLength := src.GetLength()
		if src.GetElementType().IsBigInt() != target.GetElementType().IsBigInt() {
			return vm.Undefined, vmi.NewTypeError("Cannot mix BigInt and other types, use explicit conversions")
		}
		if srcLength+targetOffset > targetLength {
			return vm.Undefined, vmi.NewRangeError("source is too large")
		}
		if src.GetElementType() == target.GetElementType() {
			es := src.GetBytesPerElement()
			sData := src.GetBufferData().GetData()
			tData := target.GetBufferData().GetData()
			sb := src.GetByteOffset()
			tb := target.GetByteOffset() + targetOffset*es
			// copy has memmove semantics, which is what cloning the source
			// first achieves when both views share a buffer.
			copy(tData[tb:tb+srcLength*es], sData[sb:sb+srcLength*es])
			return vm.Undefined, nil
		}
		vals := make([]vm.Value, srcLength) // snapshot: buffers may be shared
		for i := range vals {
			vals[i] = src.GetElement(i)
		}
		for i, v := range vals {
			target.SetElement(targetOffset+i, v)
		}
		return vm.Undefined, nil
	}

	// SetTypedArrayFromArrayLike (23.2.3.26.2).
	if target.IsOutOfBounds() {
		return vm.Undefined, vmi.NewTypeError("Cannot perform %TypedArray%.prototype.set on a detached or out-of-bounds TypedArray")
	}
	targetLength := target.GetLength()
	if source.IsUndefined() || source.Type() == vm.TypeNull {
		return vm.Undefined, vmi.NewTypeError("Cannot convert undefined or null to object")
	}
	src, err := vmi.ToObject(source)
	if err != nil {
		return vm.Undefined, err
	}
	srcLength, err := arrayLikeLength(vmi, src)
	if err != nil {
		return vm.Undefined, err
	}
	if srcLength+targetOffset > targetLength {
		return vm.Undefined, vmi.NewRangeError("source is too large")
	}
	for k := 0; k < srcLength; k++ {
		v, err := vmi.GetProperty(src, strconv.Itoa(k))
		if err != nil {
			return vm.Undefined, err
		}
		if err := vmi.TypedArraySetElement(target, float64(targetOffset+k), v); err != nil {
			return vm.Undefined, err
		}
	}
	return vm.Undefined, nil
}

// toIntegerOrInfinityFloat is ToIntegerOrInfinity as a float64 (so
// +/-Infinity survive): ToNumber via ToPrimitive (user valueOf may throw),
// NaN -> 0, otherwise truncated toward zero.
func toIntegerOrInfinityFloat(vmi *vm.VM, v vm.Value) (float64, error) {
	if v.Type() == vm.TypeSymbol {
		return 0, vmi.NewTypeError("Cannot convert a Symbol value to a number")
	}
	if v.Type() == vm.TypeBigInt {
		return 0, vmi.NewTypeError("Cannot convert a BigInt value to a number")
	}
	if isObjectValue(v) {
		vmi.EnterHelperCall()
		v = vmi.ToPrimitive(v, "number")
		vmi.ExitHelperCall()
		if vmi.IsUnwinding() || vmi.IsHandlerFound() {
			return 0, ErrVMUnwinding
		}
		return toIntegerOrInfinityFloat(vmi, v)
	}
	f := v.ToFloat()
	if math.IsNaN(f) {
		return 0, nil
	}
	return math.Trunc(f) + 0, nil // + 0 turns -0 into +0
}

// sameValueZero is SameValueZero(x, y).
func sameValueZero(x, y vm.Value) bool {
	if x.IsNumber() && y.IsNumber() {
		a, b := x.ToFloat(), y.ToFloat()
		return a == b || (math.IsNaN(a) && math.IsNaN(b))
	}
	return x.StrictlyEquals(y)
}

// typedArraySearch implements %TypedArray%.prototype.includes, indexOf and
// lastIndexOf (23.2.3.16/17/20): the length is read once up front, an empty
// array answers without coercing fromIndex, and elements are re-read with
// [[Get]]/[[HasProperty]] semantics so a buffer shrunk by fromIndex's
// valueOf reads as undefined / absent.
func typedArraySearch(vmi *vm.VM, ta *vm.TypedArrayObject, args []vm.Value, mode string) (vm.Value, error) {
	notFound := vm.NumberValue(-1)
	if mode == "includes" {
		notFound = vm.False
	}
	length := ta.GetLength()
	if length == 0 {
		return notFound, nil
	}
	search := vm.Undefined
	if len(args) > 0 {
		search = args[0]
	}
	lenF := float64(length)
	if mode == "lastIndexOf" {
		n := lenF - 1
		if len(args) > 1 {
			var err error
			if n, err = toIntegerOrInfinityFloat(vmi, args[1]); err != nil {
				return vm.Undefined, err
			}
		}
		if math.IsInf(n, -1) {
			return notFound, nil
		}
		var k float64
		if n >= 0 {
			k = math.Min(n, lenF-1)
		} else {
			k = lenF + n
		}
		for ; k >= 0; k-- {
			if ta.IsValidIntegerIndex(k) && ta.GetElement(int(k)).StrictlyEquals(search) {
				return vm.NumberValue(k), nil
			}
		}
		return notFound, nil
	}
	n := 0.0
	if len(args) > 1 {
		var err error
		if n, err = toIntegerOrInfinityFloat(vmi, args[1]); err != nil {
			return vm.Undefined, err
		}
	}
	if math.IsInf(n, 1) {
		return notFound, nil
	}
	k := n
	if k < 0 {
		k = math.Max(lenF+n, 0)
	}
	for ; k < lenF; k++ {
		if mode == "includes" {
			elem := vm.Undefined
			if ta.IsValidIntegerIndex(k) {
				elem = ta.GetElement(int(k))
			}
			if sameValueZero(search, elem) {
				return vm.True, nil
			}
			continue
		}
		if ta.IsValidIntegerIndex(k) && ta.GetElement(int(k)).StrictlyEquals(search) {
			return vm.NumberValue(k), nil
		}
	}
	return notFound, nil
}

// typedArrayWith is %TypedArray%.prototype.with(index, value) (23.2.3.36).
func typedArrayWith(vmi *vm.VM, thisVal vm.Value, ta *vm.TypedArrayObject, args []vm.Value) (vm.Value, error) {
	length := ta.GetLength()
	indexArg, valueArg := vm.Undefined, vm.Undefined
	if len(args) > 0 {
		indexArg = args[0]
	}
	if len(args) > 1 {
		valueArg = args[1]
	}
	rel, err := toIntegerOrInfinityFloat(vmi, indexArg)
	if err != nil {
		return vm.Undefined, err
	}
	actual := rel
	if rel < 0 {
		actual = float64(length) + rel
	}
	numeric, err := vmi.TypedArrayToNumeric(ta.GetElementType(), valueArg)
	if err != nil {
		return vm.Undefined, err
	}
	if !ta.IsValidIntegerIndex(actual) {
		return vm.Undefined, vmi.NewRangeError("Invalid typed array index")
	}
	out := vm.NewTypedArray(ta.GetElementType(), length, 0, 0)
	dst := out.AsTypedArray()
	for k := 0; k < length; k++ {
		if float64(k) == actual {
			dst.SetElement(k, numeric)
		} else if ta.IsValidIntegerIndex(float64(k)) {
			dst.SetElement(k, ta.GetElement(k))
		} else {
			// Get(O, k) is undefined: ToNumber gives NaN, ToBigInt throws.
			if err := vmi.TypedArraySetElement(dst, float64(k), vm.Undefined); err != nil {
				return vm.Undefined, err
			}
		}
	}
	return out, nil
}

// typedArrayCompare is the default typed array sort order (23.2.4.7
// CompareTypedArrayElements without comparefn): numeric, -0 before +0,
// NaN last; BigInts by value.
func typedArrayCompare(x, y vm.Value) int {
	if x.IsBigInt() && y.IsBigInt() {
		return x.AsBigInt().Cmp(y.AsBigInt())
	}
	a, b := x.ToFloat(), y.ToFloat()
	switch {
	case math.IsNaN(a) && math.IsNaN(b):
		return 0
	case math.IsNaN(a):
		return 1
	case math.IsNaN(b):
		return -1
	case a < b:
		return -1
	case a > b:
		return 1
	case a == 0 && b == 0:
		sa, sb := math.Signbit(a), math.Signbit(b)
		if sa && !sb {
			return -1
		}
		if !sa && sb {
			return 1
		}
	}
	return 0
}

// typedArraySortValues sorts vals stably with comparefn (or the default
// order), per CompareTypedArrayElements: ToNumber of the callback's
// result, NaN treated as +0. The first abrupt completion aborts the sort.
func typedArraySortValues(vmi *vm.VM, vals []vm.Value, comparefn vm.Value) error {
	cmp := func(x, y vm.Value) (int, error) {
		if comparefn.IsUndefined() {
			return typedArrayCompare(x, y), nil
		}
		r, err := vmi.Call(comparefn, vm.Undefined, []vm.Value{x, y})
		if err != nil {
			return 0, err
		}
		f, err := toIntegerOrInfinityFloatNoTrunc(vmi, r)
		if err != nil {
			return 0, err
		}
		switch {
		case f < 0:
			return -1, nil
		case f > 0:
			return 1, nil
		}
		return 0, nil
	}
	buf := make([]vm.Value, len(vals))
	var mergeSort func(lo, hi int) error
	mergeSort = func(lo, hi int) error {
		if hi-lo < 2 {
			return nil
		}
		mid := (lo + hi) / 2
		if err := mergeSort(lo, mid); err != nil {
			return err
		}
		if err := mergeSort(mid, hi); err != nil {
			return err
		}
		i, j, k := lo, mid, lo
		for i < mid && j < hi {
			c, err := cmp(vals[j], vals[i])
			if err != nil {
				return err
			}
			if c < 0 {
				buf[k] = vals[j]
				j++
			} else {
				buf[k] = vals[i]
				i++
			}
			k++
		}
		for ; i < mid; i, k = i+1, k+1 {
			buf[k] = vals[i]
		}
		for ; j < hi; j, k = j+1, k+1 {
			buf[k] = vals[j]
		}
		copy(vals[lo:hi], buf[lo:hi])
		return nil
	}
	return mergeSort(0, len(vals))
}

// toIntegerOrInfinityFloatNoTrunc is ToNumber (observable) with NaN -> 0.
func toIntegerOrInfinityFloatNoTrunc(vmi *vm.VM, v vm.Value) (float64, error) {
	if v.Type() == vm.TypeSymbol {
		return 0, vmi.NewTypeError("Cannot convert a Symbol value to a number")
	}
	if v.Type() == vm.TypeBigInt {
		return 0, vmi.NewTypeError("Cannot convert a BigInt value to a number")
	}
	if isObjectValue(v) {
		vmi.EnterHelperCall()
		v = vmi.ToPrimitive(v, "number")
		vmi.ExitHelperCall()
		if vmi.IsUnwinding() || vmi.IsHandlerFound() {
			return 0, ErrVMUnwinding
		}
		return toIntegerOrInfinityFloatNoTrunc(vmi, v)
	}
	f := v.ToFloat()
	if math.IsNaN(f) {
		return 0, nil
	}
	return f, nil
}

// typedArraySort implements %TypedArray%.prototype.sort and toSorted
// (23.2.3.29 / 23.2.3.33).
func typedArraySort(vmi *vm.VM, thisVal vm.Value, args []vm.Value, copying bool) (vm.Value, error) {
	comparefn := vm.Undefined
	if len(args) > 0 {
		comparefn = args[0]
	}
	if !comparefn.IsUndefined() && !comparefn.IsCallable() {
		return vm.Undefined, vmi.NewTypeError("The comparison function must be either a function or undefined")
	}
	ta := thisVal.AsTypedArray()
	if ta == nil {
		return vm.Undefined, vmi.NewTypeError("%TypedArray%.prototype.sort called on non-TypedArray object")
	}
	if ta.IsOutOfBounds() {
		return vm.Undefined, vmi.NewTypeError("Cannot sort a detached or out-of-bounds TypedArray")
	}
	length := ta.GetLength()
	vals := make([]vm.Value, length)
	for i := range vals {
		vals[i] = ta.GetElement(i)
	}
	if err := typedArraySortValues(vmi, vals, comparefn); err != nil {
		return vm.Undefined, err
	}
	target, result := ta, thisVal
	if copying {
		result = vm.NewTypedArray(ta.GetElementType(), length, 0, 0)
		target = result.AsTypedArray()
	}
	for i, v := range vals {
		target.SetElement(i, v) // no-op past a shrunk end
	}
	return result, nil
}

// typedArraySubarray is %TypedArray%.prototype.subarray(start, end)
// (23.2.3.30).
func typedArraySubarray(vmi *vm.VM, thisVal vm.Value, args []vm.Value) (vm.Value, error) {
	ta := thisVal.AsTypedArray()
	if ta == nil {
		return vm.Undefined, vmi.NewTypeError("%TypedArray%.prototype.subarray called on non-TypedArray object")
	}
	srcLength := 0
	if !ta.IsOutOfBounds() {
		srcLength = ta.GetLength()
	}
	startArg, endArg := vm.Undefined, vm.Undefined
	if len(args) > 0 {
		startArg = args[0]
	}
	if len(args) > 1 {
		endArg = args[1]
	}
	relStart, err := toIntegerOrInfinityFloat(vmi, startArg)
	if err != nil {
		return vm.Undefined, err
	}
	startIndex := clampRelativeIndexF(relStart, srcLength)
	es := ta.GetBytesPerElement()
	beginByteOffset := ta.GetByteOffset() + startIndex*es
	var bufVal vm.Value
	if sab := ta.GetSharedBuffer(); sab != nil {
		bufVal = vm.NewSharedArrayBufferFromObject(sab)
	} else {
		bufVal = vm.NewArrayBufferFromObject(ta.GetBuffer())
	}
	ctorArgs := []vm.Value{bufVal, vm.NumberValue(float64(beginByteOffset))}
	if !(ta.IsLengthTracking() && endArg.IsUndefined()) {
		endIndex := srcLength
		if !endArg.IsUndefined() {
			relEnd, err := toIntegerOrInfinityFloat(vmi, endArg)
			if err != nil {
				return vm.Undefined, err
			}
			endIndex = clampRelativeIndexF(relEnd, srcLength)
		}
		newLength := endIndex - startIndex
		if newLength < 0 {
			newLength = 0
		}
		ctorArgs = append(ctorArgs, vm.NumberValue(float64(newLength)))
	}

	// TypedArraySpeciesCreate(O, argumentsList).
	ctor, isDefault, err := typedArraySpeciesConstructor(vmi, thisVal)
	if err != nil {
		return vm.Undefined, err
	}
	if isDefault {
		kind := ta.GetElementType()
		var out vm.Value
		if sab := ta.GetSharedBuffer(); sab != nil {
			off, ln, err := computeSharedBufferViewOffsetLength(vmi, sab, ctorArgs, es)
			if err != nil {
				return vm.Undefined, err
			}
			out = vm.NewTypedArray(kind, sab, off, ln)
		} else {
			off, ln, err := computeBufferViewOffsetLength(vmi, ta.GetBuffer(), ctorArgs, es)
			if err != nil {
				return vm.Undefined, err
			}
			out = vm.NewTypedArray(kind, ta.GetBuffer(), off, ln)
		}
		return out, nil
	}
	newTA, out, err := typedArrayCreateFromConstructor(vmi, ctor, ctorArgs)
	if err != nil {
		return vm.Undefined, err
	}
	if newTA.GetElementType().IsBigInt() != ta.GetElementType().IsBigInt() {
		return vm.Undefined, vmi.NewTypeError("TypedArray species constructor returned an array with a different content type")
	}
	return out, nil
}

// clampRelativeIndexF is clampRelativeIndex for a ToIntegerOrInfinity
// result that may be infinite.
func clampRelativeIndexF(rel float64, length int) int {
	l := float64(length)
	if rel < 0 {
		rel += l
		if rel < 0 {
			return 0
		}
		return int(rel)
	}
	if rel > l {
		return length
	}
	return int(rel)
}
