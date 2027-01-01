package builtins

import (
	"github.com/nooga/paserati/pkg/types"
	"github.com/nooga/paserati/pkg/vm"
)

type BooleanInitializer struct{}

func (b *BooleanInitializer) Name() string {
	return "Boolean"
}

func (b *BooleanInitializer) Priority() int {
	return 340 // After Number (350), before String (300)
}

func (b *BooleanInitializer) InitTypes(ctx *TypeContext) error {
	// Create Boolean constructor type first (needed for constructor property)
	booleanCtorType := types.NewSimpleFunction([]types.Type{types.Any}, types.Boolean)

	// Create Boolean.prototype type with all methods
	// Note: 'this' is implicit and not included in type signatures
	booleanProtoType := types.NewObjectType().
		WithProperty("toString", types.NewSimpleFunction([]types.Type{}, types.String)).
		WithProperty("valueOf", types.NewSimpleFunction([]types.Type{}, types.Boolean)).
		WithProperty("constructor", types.Any) // Avoid circular reference, use Any for constructor property

	// Register boolean primitive prototype
	ctx.SetPrimitivePrototype("boolean", booleanProtoType)
	// The Boolean interface (the wrapper object type) is the prototype's
	// shape; `boolean` is assignable to it, but not the other way round.
	booleanProtoType.DisplayName = "Boolean"
	if err := ctx.DefineTypeAlias("Boolean", booleanProtoType); err != nil {
		return err
	}

	// Add prototype property to constructor
	booleanCtorType = booleanCtorType.WithProperty("prototype", booleanProtoType).
		WithConstructSignature(wrapperSignature(booleanProtoType))

	// Define Boolean constructor in global environment
	return ctx.DefineGlobal("Boolean", booleanCtorType)
}

func (b *BooleanInitializer) InitRuntime(ctx *RuntimeContext) error {
	vmInstance := ctx.VM

	// Get Object.prototype for inheritance
	objectProto := vmInstance.ObjectPrototype

	// Create Boolean.prototype inheriting from Object.prototype
	// Boolean.prototype itself is a Boolean wrapper object with [[PrimitiveValue]] = false
	booleanProto := vm.NewObject(objectProto).AsPlainObject()
	booleanProto.SetInternal("[[PrimitiveValue]]", vm.BooleanValue(false))

	// Add Boolean prototype methods
	booleanProto.SetOwnNonEnumerable("toString", vm.NewNativeFunction(0, false, "toString", func(args []vm.Value) (vm.Value, error) {
		thisBool := vmInstance.GetThis()

		// If this is a primitive boolean, convert it
		if thisBool.Type() == vm.TypeBoolean {
			boolVal := thisBool.AsBoolean()
			if boolVal {
				return vm.NewString("true"), nil
			}
			return vm.NewString("false"), nil
		}

		// If this is a Boolean wrapper object, extract [[PrimitiveValue]]
		if thisBool.IsObject() {
			if primitiveVal, exists := thisBool.AsPlainObject().GetInternal("[[PrimitiveValue]]"); exists {
				if primitiveVal.Type() == vm.TypeBoolean {
					boolVal := primitiveVal.AsBoolean()
					if boolVal {
						return vm.NewString("true"), nil
					}
					return vm.NewString("false"), nil
				}
			}
		}

		return vm.Undefined, vmInstance.NewTypeError("Boolean.prototype.toString requires that 'this' be a Boolean")
	}))

	booleanProto.SetOwnNonEnumerable("valueOf", vm.NewNativeFunction(0, false, "valueOf", func(args []vm.Value) (vm.Value, error) {
		thisBool := vmInstance.GetThis()

		// If this is a primitive boolean, return it
		if thisBool.Type() == vm.TypeBoolean {
			return thisBool, nil
		}

		// If this is a Boolean wrapper object, extract [[PrimitiveValue]]
		if thisBool.IsObject() {
			if primitiveVal, exists := thisBool.AsPlainObject().GetInternal("[[PrimitiveValue]]"); exists {
				// Must be a boolean [[PrimitiveValue]], not string or number
				if primitiveVal.Type() == vm.TypeBoolean {
					return primitiveVal, nil
				}
			}
		}

		return vm.Undefined, vmInstance.NewTypeError("Boolean.prototype.valueOf requires that 'this' be a Boolean")
	}))

	// Set Boolean.prototype
	vmInstance.BooleanPrototype = vm.NewValueFromPlainObject(booleanProto)

	// Create Boolean constructor function
	booleanConstructor := vm.NewConstructorWithProps(1, false, "Boolean", func(args []vm.Value) (vm.Value, error) {
		// ToBoolean(value): every object is true; no user code runs.
		primitiveValue := len(args) > 0 && args[0].IsTruthy()

		// If called with 'new', return a Boolean wrapper object
		if vmInstance.IsConstructorCall() {
			return withNewTargetPrototype(vmInstance, vmInstance.NewBooleanObject(primitiveValue), "%BooleanPrototype%")
		}
		// Otherwise, return primitive boolean (type coercion)
		return vm.BooleanValue(primitiveValue), nil
	})

	// Add prototype property to constructor
	booleanConstructor.AsNativeFunctionWithProps().Properties.DefineFixedProperty("prototype", vmInstance.BooleanPrototype)

	// Set constructor property on prototype
	booleanProto.SetOwnNonEnumerable("constructor", booleanConstructor)

	// Define Boolean constructor in global scope
	return ctx.DefineGlobal("Boolean", booleanConstructor)
}
