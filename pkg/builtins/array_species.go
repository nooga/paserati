package builtins

import (
	"fmt"

	"github.com/nooga/paserati/pkg/vm"
)

// This file holds the Array.prototype methods that build a new array
// through ArraySpeciesCreate (ECMA-262 10.4.2.3) and fill it with
// CreateDataPropertyOrThrow: concat, filter, map, slice, splice, flat and
// flatMap. A subclass instance (or any array whose constructor's
// @@species says so) gets its result from that constructor, and a result
// object that refuses a property (non-extensible, non-configurable
// element) makes the method throw.

// arrayCreate is ArrayCreate(length) (10.4.2.2).
func arrayCreate(vmi *vm.VM, length int) (vm.Value, error) {
	if err := checkArrayCreateLength(vmi, length); err != nil {
		return vm.Undefined, err
	}
	a := vm.NewArray()
	if length > 0 {
		a.AsArray().SetLength(length)
	}
	return a, nil
}

// arraySpeciesCreate is ArraySpeciesCreate(originalArray, length).
func arraySpeciesCreate(vmi *vm.VM, original vm.Value, length int) (vm.Value, error) {
	isArr, err := isArraySpec(vmi, original)
	if err != nil {
		return vm.Undefined, err
	}
	if !isArr {
		return arrayCreate(vmi, length)
	}
	c, err := vmi.GetProperty(original, "constructor")
	if err != nil {
		return vm.Undefined, err
	}
	// Fast path: the current realm's %Array% (its @@species getter is the
	// built-in one returning Array itself unless someone redefined it).
	if vmi.IsConstructor(c) {
		realm, err := vmi.GetFunctionRealm(c)
		if err != nil {
			return vm.Undefined, err
		}
		if realm != nil && realm != vmi.CurrentRealm() && realm.ArrayConstructor.Is(c) {
			// Step 4.c: another realm's %Array% means "use our own".
			c = vm.Undefined
		}
	}
	if c.IsObject() || c.IsCallable() {
		species, _, err := vmi.GetSymbolPropertyWithGetter(c, vmi.SymbolSpecies)
		if err != nil {
			return vm.Undefined, err
		}
		c = species
		if c.Type() == vm.TypeNull {
			c = vm.Undefined
		}
	}
	if c.Type() == vm.TypeUndefined || c.Is(vmi.ArrayConstructor) {
		return arrayCreate(vmi, length)
	}
	if !vmi.IsConstructor(c) {
		return vm.Undefined, vmi.NewTypeError("object.constructor[Symbol.species] is not a constructor")
	}
	return vmi.Construct(c, []vm.Value{vm.NumberValue(float64(length))})
}

// createDataPropertyOrThrowFast is createDataPropertyOrThrow with a direct
// element store for an ordinary array that can't refuse it.
func createDataPropertyOrThrowFast(vmi *vm.VM, a vm.Value, k int, v vm.Value) error {
	if a.Type() == vm.TypeArray {
		if arr := a.AsArray(); arr.CanFastDefineIndex(k) {
			arr.Set(k, v)
			return nil
		}
	}
	return createDataPropertyOrThrow(vmi, a, k, v)
}

// relativeIndex clamps ToIntegerOrInfinity(arg) relative to length, as
// slice/splice do for their start/end arguments.
func relativeIndex(rel, length int) int {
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

func arrayThisObject(vmi *vm.VM, method string) (vm.Value, error) {
	thisVal := vmi.GetThis()
	if thisVal.Type() == vm.TypeUndefined || thisVal.Type() == vm.TypeNull {
		return vm.Undefined, vmi.NewTypeError("Array.prototype." + method + " called on null or undefined")
	}
	if thisVal.IsObject() || thisVal.IsCallable() {
		return thisVal, nil
	}
	return vmi.ToObject(thisVal)
}

func arrayIntArg(vmi *vm.VM, args []vm.Value, i int, def int) (int, error) {
	if i >= len(args) || args[i].IsUndefined() {
		return def, nil
	}
	return toIntegerOrInfinityWithVM(vmi, args[i])
}

// arraySlice is Array.prototype.slice (23.1.3.28).
func arraySlice(vmi *vm.VM, args []vm.Value) (vm.Value, error) {
	o, err := arrayThisObject(vmi, "slice")
	if err != nil {
		return vm.Undefined, err
	}
	length, err := arrayLikeLength(vmi, o)
	if err != nil {
		return vm.Undefined, err
	}
	relStart, err := arrayIntArg(vmi, args, 0, 0)
	if err != nil {
		return vm.Undefined, err
	}
	k := relativeIndex(relStart, length)
	relEnd, err := arrayIntArg(vmi, args, 1, length)
	if err != nil {
		return vm.Undefined, err
	}
	final := relativeIndex(relEnd, length)
	count := final - k
	if count < 0 {
		count = 0
	}
	a, err := arraySpeciesCreate(vmi, o, count)
	if err != nil {
		return vm.Undefined, err
	}
	n := 0
	for ; k < final; k++ {
		v, exists, err := arrayLikeGet(vmi, o, k)
		if err != nil {
			return vm.Undefined, err
		}
		if exists {
			if err := createDataPropertyOrThrowFast(vmi, a, n, v); err != nil {
				return vm.Undefined, err
			}
		}
		n++
	}
	if err := setLengthOrThrow(vmi, a, n); err != nil {
		return vm.Undefined, err
	}
	return a, nil
}

// arraySplice is Array.prototype.splice (23.1.3.31).
func arraySplice(vmi *vm.VM, args []vm.Value) (vm.Value, error) {
	o, err := arrayThisObject(vmi, "splice")
	if err != nil {
		return vm.Undefined, err
	}
	length, err := arrayLikeLength(vmi, o)
	if err != nil {
		return vm.Undefined, err
	}
	relStart, err := arrayIntArg(vmi, args, 0, 0)
	if err != nil {
		return vm.Undefined, err
	}
	start := relativeIndex(relStart, length)
	var items []vm.Value
	deleteCount := 0
	switch {
	case len(args) == 0:
		deleteCount = 0
	case len(args) == 1:
		deleteCount = length - start
	default:
		dc, err := toIntegerOrInfinityWithVM(vmi, args[1])
		if err != nil {
			return vm.Undefined, err
		}
		deleteCount = min(max(dc, 0), length-start)
		items = args[2:]
	}
	itemCount := len(items)
	if length+itemCount-deleteCount > maxSafeInteger {
		return vm.Undefined, vmi.NewTypeError("Invalid array length")
	}
	a, err := arraySpeciesCreate(vmi, o, deleteCount)
	if err != nil {
		return vm.Undefined, err
	}
	for k := 0; k < deleteCount; k++ {
		v, exists, err := arrayLikeGet(vmi, o, start+k)
		if err != nil {
			return vm.Undefined, err
		}
		if exists {
			if err := createDataPropertyOrThrowFast(vmi, a, k, v); err != nil {
				return vm.Undefined, err
			}
		}
	}
	if err := setLengthOrThrow(vmi, a, deleteCount); err != nil {
		return vm.Undefined, err
	}
	newLength := length - deleteCount + itemCount
	if itemCount < deleteCount {
		for k := start; k < length-deleteCount; k++ {
			from, to := k+deleteCount, k+itemCount
			v, exists, err := arrayLikeGet(vmi, o, from)
			if err != nil {
				return vm.Undefined, err
			}
			if exists {
				if err := arrayLikeSet(vmi, o, to, v); err != nil {
					return vm.Undefined, err
				}
			} else if err := arrayLikeDelete(vmi, o, to); err != nil {
				return vm.Undefined, err
			}
		}
		for k := length; k > newLength; k-- {
			if err := arrayLikeDelete(vmi, o, k-1); err != nil {
				return vm.Undefined, err
			}
		}
	} else if itemCount > deleteCount {
		for k := length - deleteCount; k > start; k-- {
			from, to := k+deleteCount-1, k+itemCount-1
			v, exists, err := arrayLikeGet(vmi, o, from)
			if err != nil {
				return vm.Undefined, err
			}
			if exists {
				if err := arrayLikeSet(vmi, o, to, v); err != nil {
					return vm.Undefined, err
				}
			} else if err := arrayLikeDelete(vmi, o, to); err != nil {
				return vm.Undefined, err
			}
		}
	}
	for i, item := range items {
		if err := arrayLikeSet(vmi, o, start+i, item); err != nil {
			return vm.Undefined, err
		}
	}
	if err := arrayLikeSetLength(vmi, o, newLength); err != nil {
		return vm.Undefined, err
	}
	return a, nil
}

// arrayConcat is Array.prototype.concat (23.1.3.2).
func arrayConcat(vmi *vm.VM, args []vm.Value) (vm.Value, error) {
	o, err := arrayThisObject(vmi, "concat")
	if err != nil {
		return vm.Undefined, err
	}
	a, err := arraySpeciesCreate(vmi, o, 0)
	if err != nil {
		return vm.Undefined, err
	}
	n := 0
	add := func(e vm.Value) error {
		spreadable, err := isConcatSpreadable(vmi, e)
		if err != nil {
			return err
		}
		if !spreadable {
			if n >= maxSafeInteger {
				return vmi.NewTypeError("Invalid array length")
			}
			if err := createDataPropertyOrThrowFast(vmi, a, n, e); err != nil {
				return err
			}
			n++
			return nil
		}
		length, err := arrayLikeLength(vmi, e)
		if err != nil {
			return err
		}
		if n+length > maxSafeInteger {
			return vmi.NewTypeError("Invalid array length")
		}
		for k := 0; k < length; k++ {
			v, exists, err := arrayLikeGet(vmi, e, k)
			if err != nil {
				return err
			}
			if exists {
				if err := createDataPropertyOrThrowFast(vmi, a, n, v); err != nil {
					return err
				}
			}
			n++
		}
		return nil
	}
	if err := add(o); err != nil {
		return vm.Undefined, err
	}
	for _, e := range args {
		if err := add(e); err != nil {
			return vm.Undefined, err
		}
	}
	if err := setLengthOrThrow(vmi, a, n); err != nil {
		return vm.Undefined, err
	}
	return a, nil
}

func arrayCallbackArg(vmi *vm.VM, args []vm.Value) (callback, thisArg vm.Value, err error) {
	callback, thisArg = vm.Undefined, vm.Undefined
	if len(args) >= 1 {
		callback = args[0]
	}
	if len(args) >= 2 {
		thisArg = args[1]
	}
	if !callback.IsCallable() {
		s := "undefined"
		if callback.Type() != vm.TypeUndefined {
			s = callback.ToString()
		}
		return callback, thisArg, vmi.NewTypeError(fmt.Sprintf("%s is not a function", s))
	}
	return callback, thisArg, nil
}

// arrayFilter is Array.prototype.filter (23.1.3.10).
func arrayFilter(vmi *vm.VM, args []vm.Value) (vm.Value, error) {
	o, err := arrayThisObject(vmi, "filter")
	if err != nil {
		return vm.Undefined, err
	}
	length, err := arrayLikeLength(vmi, o)
	if err != nil {
		return vm.Undefined, err
	}
	callback, thisArg, err := arrayCallbackArg(vmi, args)
	if err != nil {
		return vm.Undefined, err
	}
	a, err := arraySpeciesCreate(vmi, o, 0)
	if err != nil {
		return vm.Undefined, err
	}
	to := 0
	for k := 0; k < length; k++ {
		v, exists, err := arrayLikeGet(vmi, o, k)
		if err != nil {
			return vm.Undefined, err
		}
		if !exists {
			continue
		}
		selected, err := vmi.CallArgs3(callback, thisArg, v, vm.NumberValue(float64(k)), o)
		if err != nil {
			return vm.Undefined, err
		}
		if selected.IsTruthy() {
			if err := createDataPropertyOrThrowFast(vmi, a, to, v); err != nil {
				return vm.Undefined, err
			}
			to++
		}
	}
	return a, nil
}

// arrayMap is Array.prototype.map (23.1.3.21).
func arrayMap(vmi *vm.VM, args []vm.Value) (vm.Value, error) {
	o, err := arrayThisObject(vmi, "map")
	if err != nil {
		return vm.Undefined, err
	}
	length, err := arrayLikeLength(vmi, o)
	if err != nil {
		return vm.Undefined, err
	}
	callback, thisArg, err := arrayCallbackArg(vmi, args)
	if err != nil {
		return vm.Undefined, err
	}
	a, err := arraySpeciesCreate(vmi, o, length)
	if err != nil {
		return vm.Undefined, err
	}
	for k := 0; k < length; k++ {
		v, exists, err := arrayLikeGet(vmi, o, k)
		if err != nil {
			return vm.Undefined, err
		}
		if !exists {
			continue
		}
		mapped, err := vmi.CallArgs3(callback, thisArg, v, vm.NumberValue(float64(k)), o)
		if err != nil {
			return vm.Undefined, err
		}
		if err := createDataPropertyOrThrowFast(vmi, a, k, mapped); err != nil {
			return vm.Undefined, err
		}
	}
	return a, nil
}

// flattenIntoArray is FlattenIntoArray (23.1.3.13.1); depth < 0 means
// +Infinity. It returns the next target index.
func flattenIntoArray(vmi *vm.VM, target, source vm.Value, sourceLen, start, depth int, mapper, thisArg vm.Value) (int, error) {
	targetIndex := start
	for sourceIndex := 0; sourceIndex < sourceLen; sourceIndex++ {
		element, exists, err := arrayLikeGet(vmi, source, sourceIndex)
		if err != nil {
			return 0, err
		}
		if !exists {
			continue
		}
		if mapper.IsCallable() {
			element, err = vmi.CallArgs3(mapper, thisArg, element, vm.NumberValue(float64(sourceIndex)), source)
			if err != nil {
				return 0, err
			}
		}
		shouldFlatten := false
		if depth != 0 {
			shouldFlatten, err = isArraySpec(vmi, element)
			if err != nil {
				return 0, err
			}
		}
		if shouldFlatten {
			newDepth := depth - 1
			if depth < 0 {
				newDepth = depth
			}
			elementLen, err := arrayLikeLength(vmi, element)
			if err != nil {
				return 0, err
			}
			targetIndex, err = flattenIntoArray(vmi, target, element, elementLen, targetIndex, newDepth, vm.Undefined, vm.Undefined)
			if err != nil {
				return 0, err
			}
			continue
		}
		if targetIndex >= maxSafeInteger {
			return 0, vmi.NewTypeError("Invalid array length")
		}
		if err := createDataPropertyOrThrowFast(vmi, target, targetIndex, element); err != nil {
			return 0, err
		}
		targetIndex++
	}
	return targetIndex, nil
}

// arrayFlat is Array.prototype.flat (23.1.3.13).
func arrayFlat(vmi *vm.VM, args []vm.Value) (vm.Value, error) {
	o, err := arrayThisObject(vmi, "flat")
	if err != nil {
		return vm.Undefined, err
	}
	sourceLen, err := arrayLikeLength(vmi, o)
	if err != nil {
		return vm.Undefined, err
	}
	depth := 1
	if len(args) >= 1 && !args[0].IsUndefined() {
		n, err := toNumberWithVM(vmi, args[0])
		if err != nil {
			return vm.Undefined, err
		}
		switch {
		case n != n || n <= 0:
			depth = 0
		case n > float64(maxSafeInteger):
			depth = -1
		default:
			depth = int(n)
		}
	}
	a, err := arraySpeciesCreate(vmi, o, 0)
	if err != nil {
		return vm.Undefined, err
	}
	if _, err := flattenIntoArray(vmi, a, o, sourceLen, 0, depth, vm.Undefined, vm.Undefined); err != nil {
		return vm.Undefined, err
	}
	return a, nil
}

// arrayFlatMap is Array.prototype.flatMap (23.1.3.14).
func arrayFlatMap(vmi *vm.VM, args []vm.Value) (vm.Value, error) {
	o, err := arrayThisObject(vmi, "flatMap")
	if err != nil {
		return vm.Undefined, err
	}
	sourceLen, err := arrayLikeLength(vmi, o)
	if err != nil {
		return vm.Undefined, err
	}
	mapper, thisArg, err := arrayCallbackArg(vmi, args)
	if err != nil {
		return vm.Undefined, vmi.NewTypeError("flatMap mapper is not a function")
	}
	a, err := arraySpeciesCreate(vmi, o, 0)
	if err != nil {
		return vm.Undefined, err
	}
	if _, err := flattenIntoArray(vmi, a, o, sourceLen, 0, 1, mapper, thisArg); err != nil {
		return vm.Undefined, err
	}
	return a, nil
}
