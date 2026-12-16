package builtins

import "github.com/nooga/paserati/pkg/vm"

// NewAbstractModuleSource builds %AbstractModuleSource% (source phase
// imports proposal) for the current realm: an abstract constructor that
// always throws, whose prototype carries a @@toStringTag getter answering
// the [[ModuleSourceClassName]] of a module source object. No host module
// source exists yet, so the getter answers undefined for every receiver.
// It is not a global; hosts expose it where the spec says (test262's $262).
func NewAbstractModuleSource(vmInstance *vm.VM) vm.Value {
	homeRealm := vmInstance.CurrentRealm()
	proto := vm.NewObject(vmInstance.ObjectPrototype).AsPlainObject()
	ctor := vm.NewConstructorWithProps(0, false, "AbstractModuleSource", func(args []vm.Value) (vm.Value, error) {
		return vm.Undefined, vmInstance.NewTypeErrorInRealm(homeRealm, "AbstractModuleSource is an abstract class and cannot be constructed")
	})
	ctorProps := ctor.AsNativeFunctionWithProps()
	ctorProps.HomeRealm = homeRealm
	f, t := false, true
	ctorProps.Properties.DefineOwnProperty("prototype", vm.NewValueFromPlainObject(proto), &f, &f, &f)
	proto.DefineOwnProperty("constructor", ctor, &t, &f, &t)
	if vmInstance.SymbolToStringTag.Type() == vm.TypeSymbol {
		getter := vm.NewNativeFunction(0, false, "get [Symbol.toStringTag]", func(args []vm.Value) (vm.Value, error) {
			return vm.Undefined, nil
		})
		proto.DefineAccessorPropertyByKey(vm.NewSymbolKey(vmInstance.SymbolToStringTag), getter, true, vm.Undefined, true, &f, &t)
	}
	return ctor
}

// withNewTargetPrototype finishes OrdinaryCreateFromConstructor for a built-in
// constructor that has already made its instance with the intrinsic
// prototype: when called with new, the instance's [[Prototype]] becomes
// GetPrototypeFromConstructor(NewTarget, intrinsic), which for a NewTarget
// whose "prototype" is not an object is the intrinsic of NewTarget's realm.
func withNewTargetPrototype(vmInstance *vm.VM, obj vm.Value, intrinsic string) (vm.Value, error) {
	newTarget := vmInstance.GetNewTarget()
	if newTarget.Type() == vm.TypeUndefined || obj.Type() != vm.TypeObject {
		return obj, nil
	}
	proto, err := vmInstance.GetPrototypeFromConstructor(newTarget, intrinsic)
	if err != nil {
		return vm.Undefined, err
	}
	if proto.IsObject() {
		po := obj.AsPlainObject()
		if po.GetPrototype() != proto {
			po.SetPrototype(proto)
		}
	}
	return obj, nil
}
