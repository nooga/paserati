package builtins

import (
	"github.com/nooga/paserati/pkg/types"
	"github.com/nooga/paserati/pkg/vm"
)

type SharedArrayBufferInitializer struct{}

func (s *SharedArrayBufferInitializer) Name() string {
	return "SharedArrayBuffer"
}

func (s *SharedArrayBufferInitializer) Priority() int {
	return 411 // After ArrayBuffer, before typed arrays
}

func (s *SharedArrayBufferInitializer) InitTypes(ctx *TypeContext) error {
	// Create SharedArrayBuffer.prototype type
	sharedArrayBufferProtoType := ctx.instance("SharedArrayBuffer").
		WithProperty("byteLength", types.Number).
		WithProperty("maxByteLength", types.Number).
		WithProperty("growable", types.Boolean).
		WithProperty("grow", types.NewSimpleFunction([]types.Type{types.Number}, types.Undefined))
	sharedArrayBufferProtoType.WithProperty("slice",
		types.NewOptionalFunction([]types.Type{types.Number, types.Number}, sharedArrayBufferProtoType, []bool{true, true}))

	// Create SharedArrayBuffer constructor type: new SharedArrayBuffer(length, options?)
	ctorSig := &types.Signature{
		ParameterTypes: []types.Type{types.Number, types.Any},
		ReturnType:     sharedArrayBufferProtoType,
		OptionalParams: []bool{false, true},
	}
	sharedArrayBufferCtorType := types.NewObjectType().
		WithConstructSignature(ctorSig).
		WithProperty("prototype", sharedArrayBufferProtoType)

	return ctx.DefineGlobal("SharedArrayBuffer", sharedArrayBufferCtorType)
}

func (s *SharedArrayBufferInitializer) InitRuntime(ctx *RuntimeContext) error {
	vmInstance := ctx.VM
	proto := vm.NewObject(vmInstance.ObjectPrototype).AsPlainObject()
	accEnum, accConf := false, true

	thisSAB := func(name string) (*vm.SharedArrayBufferObject, error) {
		b := vmInstance.GetThis().AsSharedArrayBuffer()
		if b == nil {
			return nil, vmInstance.NewTypeError("SharedArrayBuffer.prototype." + name + " called on incompatible receiver")
		}
		return b, nil
	}
	getter := func(name string, fn func(b *vm.SharedArrayBufferObject) vm.Value) {
		g := vm.NewNativeFunction(0, false, "get "+name, func(args []vm.Value) (vm.Value, error) {
			b, err := thisSAB(name)
			if err != nil {
				return vm.Undefined, err
			}
			return fn(b), nil
		})
		proto.DefineAccessorProperty(name, g, true, vm.Undefined, false, &accEnum, &accConf)
	}
	getter("byteLength", func(b *vm.SharedArrayBufferObject) vm.Value { return vm.NumberValue(float64(b.ByteLength())) })
	getter("maxByteLength", func(b *vm.SharedArrayBufferObject) vm.Value {
		if b.IsGrowable() {
			return vm.NumberValue(float64(b.MaxByteLength()))
		}
		return vm.NumberValue(float64(b.ByteLength()))
	})
	getter("growable", func(b *vm.SharedArrayBufferObject) vm.Value { return vm.BooleanValue(b.IsGrowable()) })

	// SharedArrayBuffer.prototype.slice (25.2.5.6).
	proto.SetOwnNonEnumerable("slice", vm.NewNativeFunction(2, false, "slice", func(args []vm.Value) (vm.Value, error) {
		b, err := thisSAB("slice")
		if err != nil {
			return vm.Undefined, err
		}
		thisVal := vmInstance.GetThis()
		first, final, err := bufferSliceRange(vmInstance, args, b.ByteLength())
		if err != nil {
			return finishNative(vm.Undefined, err)
		}
		newLen := final - first
		if newLen < 0 {
			newLen = 0
		}
		ctor, isDefault, err := bufferSpeciesConstructor(vmInstance, thisVal)
		if err != nil {
			return vm.Undefined, err
		}
		var newVal vm.Value
		if isDefault {
			newVal = vm.NewSharedArrayBuffer(newLen)
		} else if newVal, err = vmInstance.Construct(ctor, []vm.Value{vm.NumberValue(float64(newLen))}); err != nil {
			return vm.Undefined, err
		}
		nb := newVal.AsSharedArrayBuffer()
		if nb == nil {
			return vm.Undefined, vmInstance.NewTypeError("SharedArrayBuffer species constructor did not return a SharedArrayBuffer")
		}
		if nb == b {
			return vm.Undefined, vmInstance.NewTypeError("SharedArrayBuffer species constructor returned the same buffer")
		}
		if nb.ByteLength() < newLen {
			return vm.Undefined, vmInstance.NewTypeError("SharedArrayBuffer species constructor returned a buffer that is too small")
		}
		if newLen > 0 {
			copy(nb.GetData()[:newLen], b.GetData()[first:first+newLen])
		}
		return newVal, nil
	}))

	// SharedArrayBuffer.prototype.grow (25.2.5.3).
	proto.SetOwnNonEnumerable("grow", vm.NewNativeFunction(1, false, "grow", func(args []vm.Value) (vm.Value, error) {
		b, err := thisSAB("grow")
		if err != nil {
			return vm.Undefined, err
		}
		if !b.IsGrowable() {
			return vm.Undefined, vmInstance.NewTypeError("SharedArrayBuffer.prototype.grow called on a non-growable SharedArrayBuffer")
		}
		newLen, err := toIndexValue(vmInstance, argOrUndefined(args, 0), "array buffer length")
		if err != nil {
			return finishNative(vm.Undefined, err)
		}
		if err := b.Grow(newLen); err != nil {
			return vm.Undefined, vmInstance.NewRangeError(err.Error())
		}
		return vm.Undefined, nil
	}))

	fFalse, tTrue := false, true
	proto.DefineOwnPropertyByKey(vm.NewSymbolKey(SymbolToStringTag), vm.NewString("SharedArrayBuffer"), &fFalse, &fFalse, &tTrue)

	// SharedArrayBuffer(length [, options]) (25.2.3.1).
	ctorWithProps := vm.NewConstructorWithProps(1, true, "SharedArrayBuffer", func(args []vm.Value) (vm.Value, error) {
		newTarget := vmInstance.GetNewTarget()
		if newTarget.IsUndefined() {
			return vm.Undefined, vmInstance.NewTypeError("Constructor SharedArrayBuffer requires 'new'")
		}
		size, err := toIndexValue(vmInstance, argOrUndefined(args, 0), "shared array buffer length")
		if err != nil {
			return finishNative(vm.Undefined, err)
		}
		maxByteLength, err := arrayBufferMaxByteLengthOption(vmInstance, argOrUndefined(args, 1))
		if err != nil {
			return finishNative(vm.Undefined, err)
		}
		if maxByteLength >= 0 && size > maxByteLength {
			return vm.Undefined, vmInstance.NewRangeError("Invalid array buffer length: maxByteLength must not be smaller than the initial byteLength")
		}
		p, err := vmInstance.GetPrototypeFromConstructor(newTarget, "%SharedArrayBuffer.prototype%")
		if err != nil {
			return vm.Undefined, err
		}
		if err := allocateByteLengthCheck(vmInstance, size); err != nil {
			return vm.Undefined, err
		}
		var out vm.Value
		if maxByteLength >= 0 {
			if err := allocateByteLengthCheck(vmInstance, maxByteLength); err != nil {
				return vm.Undefined, err
			}
			out = vm.NewGrowableSharedArrayBuffer(size, maxByteLength)
		} else {
			out = vm.NewSharedArrayBuffer(size)
		}
		out.AsSharedArrayBuffer().SetPrototype(p)
		return out, nil
	})
	ctorWithProps.AsNativeFunctionWithProps().Properties.DefineFixedProperty("prototype", vm.NewValueFromPlainObject(proto))
	proto.SetOwnNonEnumerable("constructor", ctorWithProps)
	vmInstance.SharedArrayBufferPrototype = vm.NewValueFromPlainObject(proto)
	defineSpeciesAccessor(vmInstance, ctorWithProps.AsNativeFunctionWithProps().Properties)
	return ctx.DefineGlobal("SharedArrayBuffer", ctorWithProps)
}
