package builtins

import (
	"strconv"

	"github.com/nooga/paserati/pkg/vm"
)

// typedArrayElementConverter converts a value for storage in ta: ToBigInt for
// a BigInt64/BigUint64 array, ToNumber otherwise (either may run user code).
type typedArrayElementConverter func(ta *vm.TypedArrayObject, val vm.Value) (vm.Value, error)

// installTypedArrayFromOf defines %TypedArray%.from and %TypedArray%.of on the
// abstract TypedArray constructor. The concrete constructors (Uint8Array, ...)
// inherit them, so `this` picks the kind of array created.
func installTypedArrayFromOf(vmInstance *vm.VM, ctorProps *vm.PlainObject, convert typedArrayElementConverter) {
	// unwound maps the "exception already pending in the VM" sentinel to the
	// (Undefined, nil) a native function returns to let it propagate.
	unwound := func(err error) (vm.Value, error) {
		if err == ErrVMUnwinding {
			return vm.Undefined, nil
		}
		return vm.Undefined, err
	}

	// TypedArrayCreateFromConstructor(C, «length») with its validation.
	create := func(c vm.Value, length int, method string) (*vm.TypedArrayObject, vm.Value, error) {
		obj, err := vmInstance.Construct(c, []vm.Value{vm.Number(float64(length))})
		if err != nil {
			return nil, vm.Undefined, err
		}
		ta := obj.AsTypedArray()
		if ta == nil {
			return nil, vm.Undefined, vmInstance.NewTypeError(method + ": constructor did not return a TypedArray")
		}
		if ta.IsOutOfBounds() {
			return nil, vm.Undefined, vmInstance.NewTypeError(method + ": constructor returned a detached TypedArray")
		}
		if ta.GetLength() < length {
			return nil, vm.Undefined, vmInstance.NewTypeError(method + ": constructor returned a TypedArray that is too short")
		}
		return ta, obj, nil
	}

	// store is Set(target, k, v, true) for an integer index: convert first
	// (which may detach the buffer), then write only if still in bounds.
	store := func(ta *vm.TypedArrayObject, k int, v vm.Value) error {
		converted, err := convert(ta, v)
		if err != nil {
			return err
		}
		if !ta.IsOutOfBounds() && k < ta.GetLength() {
			ta.SetElement(k, converted)
		}
		return nil
	}

	// %TypedArray%.from(source [, mapfn [, thisArg]])
	ctorProps.SetOwnNonEnumerable("from", vm.NewNativeFunction(1, false, "from", func(args []vm.Value) (vm.Value, error) {
		const method = "%TypedArray%.from"
		c := vmInstance.GetThis()
		if !vmInstance.IsConstructor(c) {
			return vm.Undefined, vmInstance.NewTypeError(method + ": this is not a constructor")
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
			return vm.Undefined, vmInstance.NewTypeError(method + ": mapfn is not a function")
		}
		if source.IsUndefined() || source.Type() == vm.TypeNull {
			return vm.Undefined, vmInstance.NewTypeError(method + ": source is null or undefined")
		}
		mapValue := func(v vm.Value, k int) (vm.Value, error) {
			if !mapping {
				return v, nil
			}
			return vmInstance.Call(mapfn, thisArg, []vm.Value{v, vm.Number(float64(k))})
		}

		usingIterator, hasIterator, err := vmInstance.GetSymbolPropertyWithGetter(source, vmInstance.SymbolIterator)
		if err != nil {
			return unwound(err)
		}
		if !hasIterator {
			// The getter-aware lookup above doesn't model every kind's
			// prototype (Set, generators); this one does.
			usingIterator, hasIterator = vmInstance.GetSymbolProperty(source, vmInstance.SymbolIterator)
		}
		if hasIterator && !usingIterator.IsUndefined() && usingIterator.Type() != vm.TypeNull {
			if !usingIterator.IsCallable() {
				return vm.Undefined, vmInstance.NewTypeError(method + ": Symbol.iterator is not a function")
			}
			// IterableToList(source, usingIterator); the list is complete
			// before the target exists or mapfn runs.
			list, err := vmInstance.IterableToArray(source)
			if err != nil {
				return unwound(err)
			}
			values := list.AsArray()
			n := values.Length()
			elems := make([]vm.Value, n)
			for k := range elems {
				elems[k] = values.Get(k)
			}
			ta, target, err := create(c, n, method)
			if err != nil {
				return unwound(err)
			}
			for k, v := range elems {
				mapped, err := mapValue(v, k)
				if err != nil {
					return unwound(err)
				}
				if err := store(ta, k, mapped); err != nil {
					return unwound(err)
				}
			}
			return target, nil
		}

		// Not iterable: an array-like.
		arrayLike, err := vmInstance.ToObject(source)
		if err != nil {
			return unwound(err)
		}
		lenVal, err := vmInstance.GetProperty(arrayLike, "length")
		if err != nil {
			return unwound(err)
		}
		n, err := toLengthWithVM(vmInstance, lenVal)
		if err != nil {
			return unwound(err)
		}
		ta, target, err := create(c, n, method)
		if err != nil {
			return unwound(err)
		}
		for k := 0; k < n; k++ {
			v, err := vmInstance.GetProperty(arrayLike, strconv.Itoa(k))
			if err != nil {
				return unwound(err)
			}
			mapped, err := mapValue(v, k)
			if err != nil {
				return unwound(err)
			}
			if err := store(ta, k, mapped); err != nil {
				return unwound(err)
			}
		}
		return target, nil
	}))

	// %TypedArray%.of(...items)
	ctorProps.SetOwnNonEnumerable("of", vm.NewNativeFunction(0, true, "of", func(args []vm.Value) (vm.Value, error) {
		const method = "%TypedArray%.of"
		c := vmInstance.GetThis()
		if !vmInstance.IsConstructor(c) {
			return vm.Undefined, vmInstance.NewTypeError(method + ": this is not a constructor")
		}
		ta, target, err := create(c, len(args), method)
		if err != nil {
			return unwound(err)
		}
		for k, v := range args {
			if err := store(ta, k, v); err != nil {
				return unwound(err)
			}
		}
		return target, nil
	}))
}
