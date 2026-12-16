package builtins

import "github.com/nooga/paserati/pkg/vm"

// collectionFromIterable is steps 4-8 of the Map, Set, WeakMap and WeakSet
// constructors (24.1.1.1, 24.2.2.1, 24.3.1.1, 24.4.1.1): when iterable is
// neither undefined nor null, look up target[adderName], require it to be
// callable, and feed it every value of the iterable - AddEntriesFromIterable
// for the pair-taking constructors (pairs = true), the plain value loop for
// the others. Any abrupt completion while consuming the iterator closes it.
//
// A plain Array whose @@iterator is still %Array.prototype.values% is walked
// directly instead of through an iterator object: that iterator's own next
// is always the intrinsic and it has no return method, so nothing observable
// differs. The adder is still called through the VM - it may be user code.
func collectionFromIterable(vmi *vm.VM, target, iterable vm.Value, adderName string, pairs bool, arrayValues vm.Value) error {
	if iterable.Type() == vm.TypeUndefined || iterable.Type() == vm.TypeNull {
		return nil
	}
	adder, err := vmi.GetProperty(target, adderName)
	if err != nil {
		return err
	}
	if !adder.IsCallable() {
		return vmi.NewTypeError("'" + adder.TypeName() + "' returned for property '" + adderName + "' of object is not a function")
	}

	add := func(item vm.Value) error {
		if !pairs {
			_, err := vmi.Call(adder, target, []vm.Value{item})
			return err
		}
		if !isObjectValue(item) {
			return vmi.NewTypeError("Iterator value " + item.ToString() + " is not an entry object")
		}
		k, err := vmi.GetProperty(item, "0")
		if err != nil {
			return err
		}
		v, err := vmi.GetProperty(item, "1")
		if err != nil {
			return err
		}
		_, err = vmi.Call(adder, target, []vm.Value{k, v})
		return err
	}

	if iterable.Type() == vm.TypeArray && arrayValues.Type() != vm.TypeUndefined {
		if m, found, err := vmi.GetSymbolPropertyWithGetter(iterable, SymbolIterator); err != nil {
			return err
		} else if found && m == arrayValues {
			arr := iterable.AsArray()
			for i := 0; i < arr.Length(); i++ {
				item, _, err := arrayLikeGet(vmi, iterable, i)
				if err != nil {
					return err
				}
				if err := add(item); err != nil {
					return err
				}
			}
			return nil
		}
	}

	rec, err := getIterator(vmi, iterable)
	if err != nil {
		return err
	}
	for {
		item, done, err := iteratorStepValue(vmi, rec)
		if err != nil {
			return err
		}
		if done {
			return nil
		}
		if err := add(item); err != nil {
			return iteratorClose(vmi, rec.iter, err)
		}
	}
}

// arrayValuesIntrinsic returns %Array.prototype.values% as installed on
// Array.prototype[@@iterator], or undefined when it is not available.
func arrayValuesIntrinsic(vmi *vm.VM) vm.Value {
	if vmi.ArrayPrototype.Type() != vm.TypeObject {
		return vm.Undefined
	}
	if v, ok := vmi.ArrayPrototype.AsPlainObject().GetOwnByKey(vm.NewSymbolKey(SymbolIterator)); ok {
		return v
	}
	return vm.Undefined
}
