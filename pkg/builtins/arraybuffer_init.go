package builtins

import (
	"github.com/nooga/paserati/pkg/types"
	"github.com/nooga/paserati/pkg/vm"
)

type ArrayBufferInitializer struct{}

func (a *ArrayBufferInitializer) Name() string {
	return "ArrayBuffer"
}

func (a *ArrayBufferInitializer) Priority() int {
	return 410 // After basic types, before typed arrays
}

func (a *ArrayBufferInitializer) InitTypes(ctx *TypeContext) error {
	// Create ArrayBuffer.prototype type
	arrayBufferProtoType := ctx.instance("ArrayBuffer")
	ofLength := func(ret types.Type) types.Type {
		return types.NewOptionalFunction([]types.Type{types.Number}, ret, []bool{true})
	}
	arrayBufferProtoType.
		WithProperty("byteLength", types.Number).
		WithProperty("maxByteLength", types.Number).
		WithProperty("resizable", types.Boolean).
		WithProperty("detached", types.Boolean).
		WithProperty("resize", ofLength(types.Void)).
		WithProperty("transfer", ofLength(arrayBufferProtoType)).
		WithProperty("transferToFixedLength", ofLength(arrayBufferProtoType)).
		WithProperty("slice", types.NewOptionalFunction([]types.Type{types.Number, types.Number}, arrayBufferProtoType, []bool{true, true}))

	// Create ArrayBuffer constructor type: new ArrayBuffer(length, options?)
	ctorSig := &types.Signature{
		ParameterTypes: []types.Type{types.Number, types.Any},
		ReturnType:     arrayBufferProtoType,
		OptionalParams: []bool{false, true},
	}
	arrayBufferCtorType := types.NewObjectType().
		WithConstructSignature(ctorSig).
		WithProperty("isView", types.NewSimpleFunction([]types.Type{types.Any}, types.Boolean)).
		WithProperty("prototype", arrayBufferProtoType)

	return ctx.DefineGlobal("ArrayBuffer", arrayBufferCtorType)
}

// maxArrayBufferByteLength is an implementation-defined cap on a resizable/
// growable buffer's maxByteLength (and on ArrayBuffer.prototype.transfer's
// requested length). Resizable/growable buffers preallocate capacity up to
// maxByteLength immediately (see NewResizableArrayBuffer/
// NewGrowableSharedArrayBuffer), so without a cap well below ToIndex's
// 2^53-1 ceiling, a script-supplied value would make() an enormous slice and
// crash the process instead of raising the RangeError the spec allows
// ("if it is not possible to create a Data Block of size byteLength, throw a
// RangeError"). 1<<32 (4 GiB) is generous for any real use and still cheap
// to reject.
const maxArrayBufferByteLength = 1 << 32

// arrayBufferMaxByteLengthOption is GetArrayBufferMaxByteLengthOption
// (25.1.3.7): (-1, nil) when options is not an object or its maxByteLength
// is undefined, else ToIndex(maxByteLength).
func arrayBufferMaxByteLengthOption(vmInstance *vm.VM, optionsArg vm.Value) (int, error) {
	if !isObjectValue(optionsArg) {
		return -1, nil
	}
	maxVal, err := vmInstance.GetProperty(optionsArg, "maxByteLength")
	if err != nil {
		return -1, err
	}
	if maxVal.IsUndefined() {
		return -1, nil
	}
	return toIndexValue(vmInstance, maxVal, "maxByteLength option")
}

// allocateByteLengthCheck rejects a length the implementation cannot
// allocate (CreateByteDataBlock's RangeError).
func allocateByteLengthCheck(vmi *vm.VM, n int) error {
	if n > maxArrayBufferByteLength {
		return vmi.NewRangeError("Array buffer allocation failed")
	}
	return nil
}

func (a *ArrayBufferInitializer) InitRuntime(ctx *RuntimeContext) error {
	vmInstance := ctx.VM
	arrayBufferProto := vm.NewObject(vmInstance.ObjectPrototype).AsPlainObject()
	accEnum, accConf := false, true

	// thisArrayBuffer is RequireInternalSlot(O, [[ArrayBufferData]]) plus
	// the IsSharedArrayBuffer(O) TypeError every ArrayBuffer.prototype
	// method/getter starts with.
	thisArrayBuffer := func(name string) (*vm.ArrayBufferObject, error) {
		buffer := vmInstance.GetThis().AsArrayBuffer()
		if buffer == nil {
			return nil, vmInstance.NewTypeError("ArrayBuffer.prototype." + name + " called on incompatible receiver")
		}
		return buffer, nil
	}
	getter := func(name string, fn func(b *vm.ArrayBufferObject) vm.Value) {
		g := vm.NewNativeFunction(0, false, "get "+name, func(args []vm.Value) (vm.Value, error) {
			b, err := thisArrayBuffer(name)
			if err != nil {
				return vm.Undefined, err
			}
			return fn(b), nil
		})
		arrayBufferProto.DefineAccessorProperty(name, g, true, vm.Undefined, false, &accEnum, &accConf)
	}
	getter("byteLength", func(b *vm.ArrayBufferObject) vm.Value {
		if b.IsDetached() {
			return vm.NumberValue(0)
		}
		return vm.NumberValue(float64(len(b.GetData())))
	})
	getter("maxByteLength", func(b *vm.ArrayBufferObject) vm.Value {
		if b.IsDetached() {
			return vm.NumberValue(0)
		}
		if b.IsResizable() {
			return vm.NumberValue(float64(b.MaxByteLength()))
		}
		return vm.NumberValue(float64(len(b.GetData())))
	})
	getter("resizable", func(b *vm.ArrayBufferObject) vm.Value { return vm.BooleanValue(b.IsResizable()) })
	getter("detached", func(b *vm.ArrayBufferObject) vm.Value { return vm.BooleanValue(b.IsDetached()) })

	arrayBufferProto.SetOwnNonEnumerable("slice", vm.NewNativeFunction(2, false, "slice", func(args []vm.Value) (vm.Value, error) {
		buffer, err := thisArrayBuffer("slice")
		if err != nil {
			return vm.Undefined, err
		}
		return finishNative(arrayBufferSlice(vmInstance, vmInstance.GetThis(), buffer, args))
	}))

	arrayBufferProto.SetOwnNonEnumerable("resize", vm.NewNativeFunction(1, false, "resize", func(args []vm.Value) (vm.Value, error) {
		buffer, err := thisArrayBuffer("resize")
		if err != nil {
			return vm.Undefined, err
		}
		if !buffer.IsResizable() {
			return vm.Undefined, vmInstance.NewTypeError("ArrayBuffer.prototype.resize called on a non-resizable ArrayBuffer")
		}
		newLen, err := toIndexValue(vmInstance, argOrUndefined(args, 0), "array buffer length")
		if err != nil {
			return finishNative(vm.Undefined, err)
		}
		if buffer.IsDetached() {
			return vm.Undefined, vmInstance.NewTypeError("Cannot resize a detached ArrayBuffer")
		}
		if newLen > buffer.MaxByteLength() {
			return vm.Undefined, vmInstance.NewRangeError("ArrayBuffer.prototype.resize: new length exceeds maxByteLength")
		}
		if err := buffer.Resize(newLen); err != nil {
			return vm.Undefined, vmInstance.NewRangeError(err.Error())
		}
		return vm.Undefined, nil
	}))

	// ArrayBufferCopyAndDetach (25.1.3.3).
	transferImpl := func(name string, preserveResizability bool) func(args []vm.Value) (vm.Value, error) {
		return func(args []vm.Value) (vm.Value, error) {
			buffer, err := thisArrayBuffer(name)
			if err != nil {
				return vm.Undefined, err
			}
			newLen := len(buffer.GetData())
			if a0 := argOrUndefined(args, 0); !a0.IsUndefined() {
				if newLen, err = toIndexValue(vmInstance, a0, "array buffer length"); err != nil {
					return finishNative(vm.Undefined, err)
				}
			}
			if buffer.IsDetached() {
				return vm.Undefined, vmInstance.NewTypeError("Cannot transfer a detached ArrayBuffer")
			}
			if buffer.IsExternal() {
				return vm.Undefined, vmInstance.NewTypeError("Cannot transfer an ArrayBuffer whose memory belongs to the host")
			}
			if preserveResizability && buffer.IsResizable() && newLen > buffer.MaxByteLength() {
				return vm.Undefined, vmInstance.NewRangeError("ArrayBuffer.prototype.transfer: new length exceeds maxByteLength")
			}
			if err := allocateByteLengthCheck(vmInstance, newLen); err != nil {
				return vm.Undefined, err
			}
			newBuffer, err := buffer.Transfer(newLen, preserveResizability)
			if err != nil {
				return vm.Undefined, vmInstance.NewRangeError(err.Error())
			}
			return vm.NewArrayBufferFromObject(newBuffer), nil
		}
	}
	arrayBufferProto.SetOwnNonEnumerable("transfer", vm.NewNativeFunction(0, false, "transfer", transferImpl("transfer", true)))
	arrayBufferProto.SetOwnNonEnumerable("transferToFixedLength", vm.NewNativeFunction(0, false, "transferToFixedLength", transferImpl("transferToFixedLength", false)))

	// ArrayBuffer(length [, options]) (25.1.4.1).
	ctorWithProps := vm.NewConstructorWithProps(1, true, "ArrayBuffer", func(args []vm.Value) (vm.Value, error) {
		newTarget := vmInstance.GetNewTarget()
		if newTarget.IsUndefined() {
			return vm.Undefined, vmInstance.NewTypeError("Constructor ArrayBuffer requires 'new'")
		}
		size, err := toIndexValue(vmInstance, argOrUndefined(args, 0), "array buffer length")
		if err != nil {
			return finishNative(vm.Undefined, err)
		}
		maxByteLength, err := arrayBufferMaxByteLengthOption(vmInstance, argOrUndefined(args, 1))
		if err != nil {
			return finishNative(vm.Undefined, err)
		}
		// AllocateArrayBuffer: the length/max comparison precedes
		// OrdinaryCreateFromConstructor; the allocation follows it.
		if maxByteLength >= 0 && size > maxByteLength {
			return vm.Undefined, vmInstance.NewRangeError("Invalid array buffer length: maxByteLength must not be smaller than the initial byteLength")
		}
		proto, err := vmInstance.GetPrototypeFromConstructor(newTarget, "%ArrayBuffer.prototype%")
		if err != nil {
			return vm.Undefined, err
		}
		if err := allocateByteLengthCheck(vmInstance, size); err != nil {
			return vm.Undefined, err
		}
		if maxByteLength >= 0 {
			if err := allocateByteLengthCheck(vmInstance, maxByteLength); err != nil {
				return vm.Undefined, err
			}
		}
		var out vm.Value
		if maxByteLength >= 0 {
			out = vm.NewResizableArrayBuffer(size, maxByteLength)
		} else {
			out = vm.NewArrayBuffer(size)
		}
		out.AsArrayBuffer().SetPrototype(proto)
		return out, nil
	})
	ctorWithProps.AsNativeFunctionWithProps().Properties.DefineFixedProperty("prototype", vm.NewValueFromPlainObject(arrayBufferProto))

	ctorWithProps.AsNativeFunctionWithProps().Properties.SetOwnNonEnumerable("isView", vm.NewNativeFunction(1, false, "isView", func(args []vm.Value) (vm.Value, error) {
		t := argOrUndefined(args, 0).Type()
		return vm.BooleanValue(t == vm.TypeTypedArray || t == vm.TypeDataView), nil
	}))

	arrayBufferProto.SetOwnNonEnumerable("constructor", ctorWithProps)
	if vmInstance.SymbolToStringTag.Type() == vm.TypeSymbol {
		wFalse, eFalse, cTrue := false, false, true
		arrayBufferProto.DefineOwnPropertyByKey(vm.NewSymbolKey(vmInstance.SymbolToStringTag), vm.NewString("ArrayBuffer"), &wFalse, &eFalse, &cTrue)
	}
	vmInstance.ArrayBufferPrototype = vm.NewValueFromPlainObject(arrayBufferProto)
	defineSpeciesAccessor(vmInstance, ctorWithProps.AsNativeFunctionWithProps().Properties)
	return ctx.DefineGlobal("ArrayBuffer", ctorWithProps)
}

// bufferSliceRange computes slice's [first, final) from start/end (both
// observable ToIntegerOrInfinity) against length.
func bufferSliceRange(vmi *vm.VM, args []vm.Value, length int) (int, int, error) {
	relStart, err := toIntegerOrInfinityFloat(vmi, argOrUndefined(args, 0))
	if err != nil {
		return 0, 0, err
	}
	first := clampRelativeIndexF(relStart, length)
	final := length
	if e := argOrUndefined(args, 1); !e.IsUndefined() {
		relEnd, err := toIntegerOrInfinityFloat(vmi, e)
		if err != nil {
			return 0, 0, err
		}
		final = clampRelativeIndexF(relEnd, length)
	}
	return first, final, nil
}

// bufferSpeciesConstructor is SpeciesConstructor(O, default); isDefault
// means use the intrinsic constructor.
func bufferSpeciesConstructor(vmi *vm.VM, o vm.Value) (vm.Value, bool, error) {
	c, err := vmi.GetProperty(o, "constructor")
	if err != nil {
		return vm.Undefined, false, err
	}
	if c.IsUndefined() {
		return vm.Undefined, true, nil
	}
	if !isObjectValue(c) {
		return vm.Undefined, false, vmi.NewTypeError("object.constructor is not an object")
	}
	sp, _, err := vmi.GetSymbolPropertyWithGetter(c, vmi.SymbolSpecies)
	if err != nil {
		return vm.Undefined, false, err
	}
	if sp.Type() == 0 || sp.IsUndefined() || sp.Type() == vm.TypeNull {
		return vm.Undefined, true, nil
	}
	if !vmi.IsConstructor(sp) {
		return vm.Undefined, false, vmi.NewTypeError("object.constructor[Symbol.species] is not a constructor")
	}
	return sp, false, nil
}

// arrayBufferSlice is ArrayBuffer.prototype.slice (25.1.6.7).
func arrayBufferSlice(vmi *vm.VM, thisVal vm.Value, buffer *vm.ArrayBufferObject, args []vm.Value) (vm.Value, error) {
	if buffer.IsDetached() {
		return vm.Undefined, vmi.NewTypeError("Cannot slice a detached ArrayBuffer")
	}
	first, final, err := bufferSliceRange(vmi, args, len(buffer.GetData()))
	if err != nil {
		return vm.Undefined, err
	}
	newLen := final - first
	if newLen < 0 {
		newLen = 0
	}
	ctor, isDefault, err := bufferSpeciesConstructor(vmi, thisVal)
	if err != nil {
		return vm.Undefined, err
	}
	var newVal vm.Value
	if isDefault {
		newVal = vm.NewArrayBuffer(newLen)
	} else if newVal, err = vmi.Construct(ctor, []vm.Value{vm.NumberValue(float64(newLen))}); err != nil {
		return vm.Undefined, err
	}
	nb := newVal.AsArrayBuffer()
	if nb == nil {
		return vm.Undefined, vmi.NewTypeError("ArrayBuffer species constructor did not return an ArrayBuffer")
	}
	if nb.IsDetached() {
		return vm.Undefined, vmi.NewTypeError("ArrayBuffer species constructor returned a detached ArrayBuffer")
	}
	if nb == buffer {
		return vm.Undefined, vmi.NewTypeError("ArrayBuffer species constructor returned the same buffer")
	}
	if len(nb.GetData()) < newLen {
		return vm.Undefined, vmi.NewTypeError("ArrayBuffer species constructor returned a buffer that is too small")
	}
	if buffer.IsDetached() {
		return vm.Undefined, vmi.NewTypeError("Cannot slice a detached ArrayBuffer")
	}
	if cur := len(buffer.GetData()); first < cur {
		count := newLen
		if c := cur - first; count > c {
			count = c
		}
		copy(nb.GetData()[:count], buffer.GetData()[first:first+count])
	}
	return newVal, nil
}
