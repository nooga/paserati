package vm

// getIndexOnBigInt implements `bigint[index]` (and its optional-chaining
// form): a BigInt primitive reads through BigInt.prototype like any other
// primitive, giving undefined for a missing property. handled is false when
// the key's own toString/valueOf threw, in which case the exception is already
// pending (vm.unwinding or vm.handlerFound) and the caller must not write a
// result.
func (vm *VM) getIndexOnBigInt(base, index Value) (result Value, handled bool, err error) {
	if index.IsObject() || index.IsCallable() {
		vm.helperCallDepth++
		index = vm.toPrimitive(index, "string")
		vm.helperCallDepth--
		if vm.unwinding || vm.handlerFound {
			return Undefined, false, nil
		}
	}
	if index.Type() == TypeSymbol {
		result, err = vm.getSymbolPropertyWithReceiver(base, index, base)
		return result, true, err
	}
	result, err = vm.GetProperty(base, index.ToString())
	return result, true, err
}
