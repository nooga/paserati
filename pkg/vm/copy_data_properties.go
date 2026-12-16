package vm

// copyDataPropertiesFromProxy is CopyDataProperties (ECMA-262 7.3.25) for a
// Proxy source, shared by object spread ({...proxy}) and object rest
// ({a, ...rest} = proxy):
//
//  1. keys = source.[[OwnPropertyKeys]]() (ownKeys trap, or the target's keys)
//  2. for each key not excluded, desc = source.[[GetOwnProperty]](key)
//     (getOwnPropertyDescriptor trap); skip it unless desc exists and is
//     enumerable
//  3. value = source.[[Get]](key, source) (get trap), then
//     CreateDataProperty(dest, key, value) - symbols included.
//
// excluded keys are never passed to the getOwnPropertyDescriptor or get
// traps. The returned error is an ExceptionError for a throwing trap.
func (vm *VM) copyDataPropertiesFromProxy(dest Value, source Value, excluded []Value) error {
	proxy := source.AsProxy()
	if proxy.Revoked {
		return vm.NewTypeError("Cannot perform 'ownKeys' on a revoked Proxy")
	}
	handler := proxy.Handler()

	var keys []Value
	if trap, ok := proxyGetTrap(handler, "ownKeys"); ok && trap.IsCallable() {
		res, err := vm.Call(trap, handler, []Value{proxy.Target()})
		if err != nil {
			return err
		}
		if res.Type() != TypeArray {
			return vm.NewTypeError("ownKeys trap must return an array-like object")
		}
		arr := res.AsArray()
		keys = make([]Value, arr.Length())
		for i := range keys {
			keys[i] = arr.Get(i)
		}
	} else {
		strs, err := vm.proxyOwnKeysFallback(proxy.Target())
		if err != nil {
			return err
		}
		for _, s := range strs {
			keys = append(keys, NewString(s))
		}
		if t := proxy.Target(); t.Type() == TypeObject {
			keys = append(keys, t.AsPlainObject().OwnSymbolKeys()...)
		}
	}

	isExcluded := func(k Value) bool {
		for _, e := range excluded {
			if k.Type() == TypeSymbol {
				if e.Type() == TypeSymbol && e.Is(k) {
					return true
				}
			} else if e.Type() != TypeSymbol && e.ToString() == k.ToString() {
				return true
			}
		}
		return false
	}

	gopdTrap, hasGopd := proxyGetTrap(handler, "getOwnPropertyDescriptor")
	getTrap, hasGet := proxyGetTrap(handler, "get")
	t := true

	for _, k := range keys {
		if isExcluded(k) {
			continue
		}
		if hasGopd && gopdTrap.IsCallable() {
			desc, err := vm.Call(gopdTrap, handler, []Value{proxy.Target(), k})
			if err != nil {
				return err
			}
			if desc.Type() == TypeUndefined {
				continue
			}
			if desc.IsObject() {
				enumVal, err := vm.GetPropertyWithReceiver(desc, "enumerable", desc)
				if err != nil {
					return err
				}
				if enumVal.IsFalsey() {
					continue
				}
			}
		}

		var value Value
		var err error
		if hasGet && getTrap.IsCallable() {
			value, err = vm.Call(getTrap, handler, []Value{proxy.Target(), k, source})
		} else if k.Type() == TypeSymbol {
			value, err = vm.getSymbolPropertyWithReceiver(proxy.Target(), k, source)
		} else {
			value, err = vm.GetPropertyWithReceiver(proxy.Target(), k.ToString(), source)
		}
		if err != nil {
			return err
		}

		switch dest.Type() {
		case TypeObject:
			po := dest.AsPlainObject()
			if k.Type() == TypeSymbol {
				po.DefineOwnPropertyByKey(NewSymbolKey(k), value, &t, &t, &t)
			} else {
				po.SetOwn(k.ToString(), value)
			}
		case TypeDictObject:
			if k.Type() != TypeSymbol {
				dest.AsDictObject().SetOwn(k.ToString(), value)
			}
		}
	}
	return nil
}
