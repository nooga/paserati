package builtins

import (
	"github.com/nooga/paserati/pkg/types"
	"github.com/nooga/paserati/pkg/vm"
)

type Int16ArrayInitializer struct{}

func (i *Int16ArrayInitializer) Name() string  { return "Int16Array" }
func (i *Int16ArrayInitializer) Priority() int { return 422 }

func (i *Int16ArrayInitializer) InitTypes(ctx *TypeContext) error {
	proto := typedArrayInstanceType(ctx, ctx.instance("Int16Array"), types.Number)

	ctor := typedArrayConstructor(ctx, types.Number, proto)

	return ctx.DefineGlobal("Int16Array", ctor)
}

func (i *Int16ArrayInitializer) InitRuntime(ctx *RuntimeContext) error {
	vmx := ctx.VM
	proto := vm.NewObject(vmx.TypedArrayPrototype).AsPlainObject()

	// Set up prototype properties with correct descriptors (BYTES_PER_ELEMENT, buffer, byteLength, byteOffset, length)
	SetupTypedArrayPrototypeProperties(proto, vmx, 2)
	// Note: set, fill, subarray, slice, and Symbol.toStringTag are inherited from %TypedArray%.prototype

	// constructor (length is 3 per ECMAScript spec)
	int16EK := TypedArrayElementKind{Kind: vm.TypedArrayInt16, ElementSize: 2}
	ctor := vm.NewConstructorWithProps(3, true, "Int16Array", NumericTypedArrayCtorBody(vmx, int16EK))
	// Set up constructor properties with correct descriptors (BYTES_PER_ELEMENT, prototype)
	SetupTypedArrayConstructorProperties(ctor, proto, 2)

	// Set constructor property on prototype
	proto.SetOwnNonEnumerable("constructor", ctor)

	// Set the constructor's [[Prototype]] to TypedArray (for proper inheritance chain)
	// This makes Object.getPrototypeOf(Int16Array) === TypedArray
	ctor.AsNativeFunctionWithProps().Properties.SetPrototype(vmx.TypedArrayConstructor)

	vmx.Int16ArrayPrototype = vm.NewValueFromPlainObject(proto)
	return ctx.DefineGlobal("Int16Array", ctor)
}
