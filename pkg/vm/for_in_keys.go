package vm

import "strconv"

// for-in (ES 14.7.5.9 EnumerateObjectProperties) visits the enumerable string
// keys of an object and then of every object on its [[Prototype]] chain, where
// a key already seen - enumerable or not - on a nearer object shadows a
// farther one. OpGetOwnKeys collects an object's own keys per kind; the
// helpers here walk the rest of the chain for every kind, so a function, an
// array or a Map sees inherited enumerable properties just like a plain
// object does.

// forInOwnEnumerableKeys returns v's own enumerable string keys in
// OrdinaryOwnPropertyKeys order.
func (vm *VM) forInOwnEnumerableKeys(v Value) []string {
	switch v.Type() {
	case TypeObject:
		return v.AsPlainObject().OwnKeys()
	case TypeDictObject:
		return v.AsDictObject().OwnKeys()
	case TypeArray:
		return arrayForInOwnKeys(v.AsArray())
	case TypeArguments:
		argsObj := v.AsArguments()
		var keys []string
		for _, key := range argsObj.OwnKeys() {
			if own := argsObj.ArgumentsOwnProperty(key); own.Exists && own.Enumerable {
				keys = append(keys, key)
			}
		}
		return keys
	case TypeTypedArray:
		var keys []string
		for i := 0; i < v.AsTypedArray().GetLength(); i++ {
			keys = append(keys, strconv.Itoa(i))
		}
		if props := OwnPropertiesTable(v); props != nil {
			keys = append(keys, props.OwnKeys()...)
		}
		return keys
	}
	if props := OwnPropertiesTable(v); props != nil {
		return props.OwnKeys()
	}
	return nil
}

// markForInShadowingNames records every own string key of v, enumerable or
// not, so the same key further up the chain is skipped.
func (vm *VM) markForInShadowingNames(v Value, seen map[string]bool) {
	switch v.Type() {
	case TypeObject:
		for _, k := range v.AsPlainObject().OwnPropertyNames() {
			seen[k] = true
		}
		return
	case TypeDictObject:
		for _, k := range v.AsDictObject().OwnPropertyNames() {
			seen[k] = true
		}
		return
	case TypeArray:
		for _, k := range arrayForInOwnKeys(v.AsArray()) {
			seen[k] = true
		}
		seen["length"] = true
		return
	case TypeArguments:
		for _, k := range v.AsArguments().OwnKeys() {
			seen[k] = true
		}
		seen["length"] = true
		seen["callee"] = true
		return
	case TypeTypedArray:
		for i := 0; i < v.AsTypedArray().GetLength(); i++ {
			seen[strconv.Itoa(i)] = true
		}
	}
	if props := OwnPropertiesTable(v); props != nil {
		for _, k := range props.OwnPropertyNames() {
			seen[k] = true
		}
	}
	if v.IsCallable() {
		// Synthesized, non-enumerable own properties of functions.
		for _, k := range [...]string{"name", "length", "prototype"} {
			if HasOwnFunctionIntrinsic(v, k) {
				seen[k] = true
			}
		}
	}
}

// appendForInChainKeys walks the prototype chain starting at proto and
// appends each enumerable key not already in seen.
func (vm *VM) appendForInChainKeys(proto Value, seen map[string]bool, keys []string) []string {
	for depth := 0; depth < 100000; depth++ {
		if !(proto.IsObject() || proto.IsCallable()) || proto.Type() == TypeProxy {
			break
		}
		for _, k := range vm.forInOwnEnumerableKeys(proto) {
			if !seen[k] {
				keys = append(keys, k)
				seen[k] = true
			}
		}
		vm.markForInShadowingNames(proto, seen)
		proto = vm.prototypeOf(proto)
	}
	return keys
}

// appendInheritedForInKeys appends the inherited enumerable keys of v, whose
// own enumerable keys are already in keys.
func (vm *VM) appendInheritedForInKeys(v Value, keys []string) []string {
	seen := make(map[string]bool, len(keys))
	for _, k := range keys {
		seen[k] = true
	}
	vm.markForInShadowingNames(v, seen)
	return vm.appendForInChainKeys(vm.prototypeOf(v), seen, keys)
}

// callableInheritedHas reports whether key is found on the [[Prototype]]
// chain of the callable v - its real chain, so a class sees its parent's
// statics and a function given a prototype with setPrototypeOf sees that
// object's properties, not just Function.prototype's.
func (vm *VM) callableInheritedHas(v Value, key PropertyKey) bool {
	proto := vm.prototypeOf(v)
	for depth := 0; depth < 100000; depth++ {
		switch proto.Type() {
		case TypeNull, TypeUndefined:
			return false
		case TypeObject, TypeDictObject:
			return vm.hasPropertyByKeyFromPrototypeChain(proto, key)
		}
		if !proto.IsCallable() {
			return vm.hasPropertyByKeyFromPrototypeChain(proto, key)
		}
		if props := OwnPropertiesTable(proto); props != nil && props.HasOwnByKey(key) {
			return true
		}
		if key.isString() && HasOwnFunctionIntrinsic(proto, key.name) {
			return true
		}
		next := vm.prototypeOf(proto)
		if next == proto {
			next = vm.ObjectPrototype
		}
		proto = next
	}
	return false
}

// CallableInheritedHas is callableInheritedHas for pkg/builtins (Reflect.has).
func (vm *VM) CallableInheritedHas(v Value, key PropertyKey) bool {
	return vm.callableInheritedHas(v, key)
}
