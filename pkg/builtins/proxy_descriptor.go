package builtins

import (
	"fmt"

	"github.com/nooga/paserati/pkg/vm"
)

func init() {
	vm.ProxyGetOwnPropertyHook = proxyGetOwnProperty
}

// proxyGetOwnProperty is [[GetOwnProperty]] of a Proxy (ECMA-262 10.5.5): the
// descriptor of key, a string or symbol, as an object, or undefined. What the
// getOwnPropertyDescriptor trap returns is checked against the target.
func proxyGetOwnProperty(vmInstance *vm.VM, proxy *vm.ProxyObject, key vm.Value) (vm.Value, error) {
	if proxy.Revoked {
		return vm.Undefined, vmInstance.NewTypeError("Cannot perform 'getOwnPropertyDescriptor' on a proxy that has been revoked")
	}
	handler, target := proxy.Handler(), proxy.Target()
	trap, err := proxyGetMethod(vmInstance, handler, "getOwnPropertyDescriptor")
	if err != nil {
		return vm.Undefined, err
	}
	if trap.IsUndefined() {
		return objectGetOwnPropertyDescriptorWithVM(vmInstance, []vm.Value{target, key})
	}
	if !trap.IsCallable() {
		return vm.Undefined, vmInstance.NewTypeError("'getOwnPropertyDescriptor' on proxy: trap is not a function")
	}
	result, err := vmInstance.Call(trap, handler, []vm.Value{target, key})
	if err != nil {
		return vm.Undefined, err
	}
	// reject is the TypeError for a result that breaks an invariant.
	reject := func(did, why string) (vm.Value, error) {
		name := key.ToString()
		if key.Type() == vm.TypeSymbol {
			name = "Symbol(" + key.AsSymbol() + ")"
		}
		return vm.Undefined, vmInstance.NewTypeError(fmt.Sprintf("'getOwnPropertyDescriptor' on proxy: trap %s for property '%s'%s", did, name, why))
	}
	if !result.IsUndefined() && !result.IsObject() && !result.IsCallable() {
		return reject("returned neither object nor undefined", "")
	}

	targetDesc, err := objectGetOwnPropertyDescriptorWithVM(vmInstance, []vm.Value{target, key})
	if err != nil {
		return vm.Undefined, err
	}
	var current *vm.PlainObject // nil if the target does not have the property
	if !targetDesc.IsUndefined() {
		current = targetDesc.AsPlainObject()
	}

	if result.IsUndefined() {
		if current == nil {
			return vm.Undefined, nil
		}
		if !descriptorFlag(current, "configurable") {
			return reject("returned undefined", " which is non-configurable in the proxy target")
		}
	}
	extensible, err := objectIsExtensibleWithVM(vmInstance, []vm.Value{target})
	if err != nil {
		return vm.Undefined, err
	}
	if result.IsUndefined() {
		if !extensible.IsTruthy() {
			return reject("returned undefined", " which exists in the non-extensible proxy target")
		}
		return vm.Undefined, nil
	}

	fields, err := toPropertyDescriptorSnapshot(vmInstance, result)
	if err != nil {
		return vm.Undefined, err
	}
	desc := completePropertyDescriptor(vmInstance, fields.AsPlainObject())
	if !isCompatibleDescriptor(extensible.IsTruthy(), desc, current) {
		return reject("returned descriptor", " that is incompatible with the existing property in the proxy target")
	}
	if !descriptorFlag(desc, "configurable") {
		if current == nil || descriptorFlag(current, "configurable") {
			return reject("reported non-configurability", " which is either non-existent or configurable in the proxy target")
		}
		if desc.HasOwn("writable") && !descriptorFlag(desc, "writable") && descriptorFlag(current, "writable") {
			return reject("reported non-configurable and non-writable", " which is writable in the proxy target")
		}
	}
	return vm.NewValueFromPlainObject(desc), nil
}

// descriptorFlag reads a boolean field of a descriptor object made by this
// package; an absent one is false.
func descriptorFlag(desc *vm.PlainObject, field string) bool {
	v, _ := desc.GetOwn(field)
	return v.IsTruthy()
}

// completePropertyDescriptor is CompletePropertyDescriptor (6.2.6.6): a new
// descriptor object with the fields that are absent from desc filled in.
func completePropertyDescriptor(vmInstance *vm.VM, desc *vm.PlainObject) *vm.PlainObject {
	fields := []string{"value", "writable", "enumerable", "configurable"}
	if desc.HasOwn("get") || desc.HasOwn("set") {
		fields = []string{"get", "set", "enumerable", "configurable"}
	}
	full := vm.NewObject(vmInstance.ObjectPrototype).AsPlainObject()
	for _, field := range fields {
		v, ok := desc.GetOwn(field)
		if !ok {
			v = vm.Undefined
			if field == "writable" || field == "enumerable" || field == "configurable" {
				v = vm.False
			}
		}
		full.SetOwn(field, v)
	}
	return full
}

// isCompatibleDescriptor is IsCompatiblePropertyDescriptor (10.1.6.2) for
// complete descriptors; current is nil if there is no such property.
func isCompatibleDescriptor(extensible bool, desc, current *vm.PlainObject) bool {
	if current == nil {
		return extensible
	}
	if descriptorFlag(current, "configurable") {
		return true
	}
	same := func(field string) bool {
		a, _ := desc.GetOwn(field)
		b, _ := current.GetOwn(field)
		return sameValue(a, b)
	}
	if descriptorFlag(desc, "configurable") || !same("enumerable") || desc.HasOwn("get") != current.HasOwn("get") {
		return false
	}
	if desc.HasOwn("get") {
		return same("get") && same("set")
	}
	return descriptorFlag(current, "writable") || !descriptorFlag(desc, "writable") && same("value")
}
