package builtins

import (
	"github.com/nooga/paserati/pkg/types"
	"github.com/nooga/paserati/pkg/vm"
)

type DataViewInitializer struct{}

func (d *DataViewInitializer) Name() string {
	return "DataView"
}

func (d *DataViewInitializer) Priority() int {
	return 415 // After ArrayBuffer, before TypedArrays
}

func (d *DataViewInitializer) InitTypes(ctx *TypeContext) error {
	// Create DataView.prototype type
	dataViewProtoType := types.NewObjectType().
		WithProperty("buffer", types.Any).
		WithProperty("byteLength", types.Number).
		WithProperty("byteOffset", types.Number).
		WithProperty("getInt8", types.NewSimpleFunction([]types.Type{types.Number}, types.Number)).
		WithProperty("getUint8", types.NewSimpleFunction([]types.Type{types.Number}, types.Number)).
		WithProperty("getInt16", types.NewOptionalFunction([]types.Type{types.Number, types.Boolean}, types.Number, []bool{false, true})).
		WithProperty("getUint16", types.NewOptionalFunction([]types.Type{types.Number, types.Boolean}, types.Number, []bool{false, true})).
		WithProperty("getInt32", types.NewOptionalFunction([]types.Type{types.Number, types.Boolean}, types.Number, []bool{false, true})).
		WithProperty("getUint32", types.NewOptionalFunction([]types.Type{types.Number, types.Boolean}, types.Number, []bool{false, true})).
		WithProperty("getFloat16", types.NewOptionalFunction([]types.Type{types.Number, types.Boolean}, types.Number, []bool{false, true})).
		WithProperty("getFloat32", types.NewOptionalFunction([]types.Type{types.Number, types.Boolean}, types.Number, []bool{false, true})).
		WithProperty("getFloat64", types.NewOptionalFunction([]types.Type{types.Number, types.Boolean}, types.Number, []bool{false, true})).
		WithProperty("getBigInt64", types.NewOptionalFunction([]types.Type{types.Number, types.Boolean}, types.BigInt, []bool{false, true})).
		WithProperty("getBigUint64", types.NewOptionalFunction([]types.Type{types.Number, types.Boolean}, types.BigInt, []bool{false, true})).
		WithProperty("setInt8", types.NewSimpleFunction([]types.Type{types.Number, types.Number}, types.Undefined)).
		WithProperty("setUint8", types.NewSimpleFunction([]types.Type{types.Number, types.Number}, types.Undefined)).
		WithProperty("setInt16", types.NewOptionalFunction([]types.Type{types.Number, types.Number, types.Boolean}, types.Undefined, []bool{false, false, true})).
		WithProperty("setUint16", types.NewOptionalFunction([]types.Type{types.Number, types.Number, types.Boolean}, types.Undefined, []bool{false, false, true})).
		WithProperty("setInt32", types.NewOptionalFunction([]types.Type{types.Number, types.Number, types.Boolean}, types.Undefined, []bool{false, false, true})).
		WithProperty("setUint32", types.NewOptionalFunction([]types.Type{types.Number, types.Number, types.Boolean}, types.Undefined, []bool{false, false, true})).
		WithProperty("setFloat16", types.NewOptionalFunction([]types.Type{types.Number, types.Number, types.Boolean}, types.Undefined, []bool{false, false, true})).
		WithProperty("setFloat32", types.NewOptionalFunction([]types.Type{types.Number, types.Number, types.Boolean}, types.Undefined, []bool{false, false, true})).
		WithProperty("setFloat64", types.NewOptionalFunction([]types.Type{types.Number, types.Number, types.Boolean}, types.Undefined, []bool{false, false, true})).
		WithProperty("setBigInt64", types.NewOptionalFunction([]types.Type{types.Number, types.BigInt, types.Boolean}, types.Undefined, []bool{false, false, true})).
		WithProperty("setBigUint64", types.NewOptionalFunction([]types.Type{types.Number, types.BigInt, types.Boolean}, types.Undefined, []bool{false, false, true}))

	// Create DataView constructor type
	dataViewCtorType := types.NewObjectType().
		WithSimpleCallSignature([]types.Type{types.Any, types.Number, types.Number}, dataViewProtoType).
		WithProperty("prototype", dataViewProtoType)

	return ctx.DefineGlobal("DataView", dataViewCtorType)
}

func (d *DataViewInitializer) InitRuntime(ctx *RuntimeContext) error {
	vmInstance := ctx.VM

	dataViewProto := vm.NewObject(vmInstance.ObjectPrototype).AsPlainObject()
	if vmInstance.SymbolToStringTag.Type() == vm.TypeSymbol {
		falseVal, trueVal := false, true
		dataViewProto.DefineOwnPropertyByKey(vm.NewSymbolKey(vmInstance.SymbolToStringTag), vm.NewString("DataView"), &falseVal, &falseVal, &trueVal)
	}

	e, c := false, true
	thisDataView := func(name string) (*vm.DataViewObject, error) {
		dv := vmInstance.GetThis().AsDataView()
		if dv == nil {
			return nil, vmInstance.NewTypeError("get DataView.prototype." + name + " called on incompatible receiver")
		}
		return dv, nil
	}
	dataViewProto.DefineAccessorProperty("buffer", vm.NewNativeFunction(0, false, "get buffer", func(args []vm.Value) (vm.Value, error) {
		dv, err := thisDataView("buffer")
		if err != nil {
			return vm.Undefined, err
		}
		if dv.IsSharedBuffer() {
			return vm.NewSharedArrayBufferFromObject(dv.GetSharedBuffer()), nil
		}
		return vm.NewArrayBufferFromObject(dv.GetBuffer()), nil
	}), true, vm.Undefined, false, &e, &c)
	dataViewProto.DefineAccessorProperty("byteLength", vm.NewNativeFunction(0, false, "get byteLength", func(args []vm.Value) (vm.Value, error) {
		dv, err := thisDataView("byteLength")
		if err != nil {
			return vm.Undefined, err
		}
		if dv.IsOutOfBounds() {
			return vm.Undefined, vmInstance.NewTypeError("Cannot get byteLength of a DataView on a detached or out-of-bounds buffer")
		}
		return vm.NumberValue(float64(dv.GetByteLength())), nil
	}), true, vm.Undefined, false, &e, &c)
	dataViewProto.DefineAccessorProperty("byteOffset", vm.NewNativeFunction(0, false, "get byteOffset", func(args []vm.Value) (vm.Value, error) {
		dv, err := thisDataView("byteOffset")
		if err != nil {
			return vm.Undefined, err
		}
		if dv.IsOutOfBounds() {
			return vm.Undefined, vmInstance.NewTypeError("Cannot get byteOffset of a DataView on a detached or out-of-bounds buffer")
		}
		return vm.NumberValue(float64(dv.GetByteOffset())), nil
	}), true, vm.Undefined, false, &e, &c)

	for _, t := range dataViewElementTypes {
		t := t
		dataViewProto.SetOwnNonEnumerable("get"+t.name, vm.NewNativeFunction(1, false, "get"+t.name, func(args []vm.Value) (vm.Value, error) {
			return finishNative(dataViewGetValue(vmInstance, vmInstance.GetThis(), args, t.kind))
		}))
		dataViewProto.SetOwnNonEnumerable("set"+t.name, vm.NewNativeFunction(2, false, "set"+t.name, func(args []vm.Value) (vm.Value, error) {
			return finishNative(dataViewSetValue(vmInstance, vmInstance.GetThis(), args, t.kind))
		}))
	}

	ctorWithProps := vm.NewConstructorWithProps(1, true, "DataView", func(args []vm.Value) (vm.Value, error) {
		return finishNative(dataViewConstruct(vmInstance, args))
	})
	ctorWithProps.AsNativeFunctionWithProps().Properties.DefineFixedProperty("prototype", vm.NewValueFromPlainObject(dataViewProto))
	dataViewProto.SetOwnNonEnumerable("constructor", ctorWithProps)
	vmInstance.DataViewPrototype = vm.NewValueFromPlainObject(dataViewProto)
	return ctx.DefineGlobal("DataView", ctorWithProps)
}

var dataViewElementTypes = []struct {
	name string
	kind vm.TypedArrayKind
}{
	{"Int8", vm.TypedArrayInt8}, {"Uint8", vm.TypedArrayUint8},
	{"Int16", vm.TypedArrayInt16}, {"Uint16", vm.TypedArrayUint16},
	{"Int32", vm.TypedArrayInt32}, {"Uint32", vm.TypedArrayUint32},
	{"Float16", vm.TypedArrayFloat16}, {"Float32", vm.TypedArrayFloat32}, {"Float64", vm.TypedArrayFloat64},
	{"BigInt64", vm.TypedArrayBigInt64}, {"BigUint64", vm.TypedArrayBigUint64},
}

// toIndexValue is ToIndex (7.1.22): ToIntegerOrInfinity, then a RangeError
// outside [0, 2^53 - 1].
func toIndexValue(vmi *vm.VM, v vm.Value, what string) (int, error) {
	f, err := toIntegerOrInfinityFloat(vmi, v)
	if err != nil {
		return 0, err
	}
	if f < 0 || f > maxSafeInteger {
		return 0, vmi.NewRangeError("Invalid " + what)
	}
	return int(f), nil
}

func argOrUndefined(args []vm.Value, i int) vm.Value {
	if i < len(args) {
		return args[i]
	}
	return vm.Undefined
}

// dataViewConstruct is DataView(buffer [, byteOffset [, byteLength]])
// (25.3.2.1).
func dataViewConstruct(vmi *vm.VM, args []vm.Value) (vm.Value, error) {
	newTarget := vmi.GetNewTarget()
	if newTarget.IsUndefined() {
		return vm.Undefined, vmi.NewTypeError("Constructor DataView requires 'new'")
	}
	bufferArg := argOrUndefined(args, 0)
	var buffer vm.BufferData
	var fixedLength bool
	if ab := bufferArg.AsArrayBuffer(); ab != nil {
		buffer = ab
		fixedLength = !ab.IsResizable()
	} else if sab := bufferArg.AsSharedArrayBuffer(); sab != nil {
		buffer = sab
		fixedLength = !sab.IsGrowable()
	} else {
		return vm.Undefined, vmi.NewTypeError("First argument to DataView constructor must be an ArrayBuffer")
	}
	offset, err := toIndexValue(vmi, argOrUndefined(args, 1), "DataView byteOffset")
	if err != nil {
		return vm.Undefined, err
	}
	if buffer.IsDetached() {
		return vm.Undefined, vmi.NewTypeError("Cannot construct a DataView on a detached ArrayBuffer")
	}
	bufLen := len(buffer.GetData())
	if offset > bufLen {
		return vm.Undefined, vmi.NewRangeError("Start offset is outside the bounds of the buffer")
	}
	byteLengthArg := argOrUndefined(args, 2)
	trackLength := false
	viewByteLength := 0
	if byteLengthArg.IsUndefined() {
		if fixedLength {
			viewByteLength = bufLen - offset
		} else {
			trackLength = true
		}
	} else {
		if viewByteLength, err = toIndexValue(vmi, byteLengthArg, "DataView byteLength"); err != nil {
			return vm.Undefined, err
		}
		if offset+viewByteLength > bufLen {
			return vm.Undefined, vmi.NewRangeError("Invalid DataView length")
		}
	}
	// OrdinaryCreateFromConstructor: the prototype lookup can run user
	// code that detaches or resizes the buffer, so re-check afterwards.
	proto, err := vmi.GetPrototypeFromConstructor(newTarget, "%DataView.prototype%")
	if err != nil {
		return vm.Undefined, err
	}
	if buffer.IsDetached() {
		return vm.Undefined, vmi.NewTypeError("Cannot construct a DataView on a detached ArrayBuffer")
	}
	bufLen = len(buffer.GetData())
	if offset > bufLen {
		return vm.Undefined, vmi.NewRangeError("Start offset is outside the bounds of the buffer")
	}
	if !byteLengthArg.IsUndefined() && offset+viewByteLength > bufLen {
		return vm.Undefined, vmi.NewRangeError("Invalid DataView length")
	}
	out := vm.NewDataView(buffer, offset, viewByteLength, trackLength)
	out.AsDataView().SetPrototype(proto)
	return out, nil
}

// dataViewGetValue is GetViewValue (25.3.1.5).
func dataViewGetValue(vmi *vm.VM, view vm.Value, args []vm.Value, kind vm.TypedArrayKind) (vm.Value, error) {
	dv := view.AsDataView()
	if dv == nil {
		return vm.Undefined, vmi.NewTypeError("DataView.prototype.get" + kind.Name() + " called on incompatible receiver")
	}
	getIndex, err := toIndexValue(vmi, argOrUndefined(args, 0), "DataView offset")
	if err != nil {
		return vm.Undefined, err
	}
	littleEndian := argOrUndefined(args, 1).IsTruthy()
	if dv.IsOutOfBounds() {
		return vm.Undefined, vmi.NewTypeError("Cannot read from a DataView on a detached or out-of-bounds buffer")
	}
	size := kind.BytesPerElement()
	if getIndex+size > dv.GetByteLength() {
		return vm.Undefined, vmi.NewRangeError("Offset is outside the bounds of the DataView")
	}
	start := dv.GetByteOffset() + getIndex
	var raw [8]byte
	copy(raw[:size], dv.GetBufferData().GetData()[start:start+size])
	if !littleEndian {
		reverseBytes(raw[:size])
	}
	return vm.DecodeElement(kind, raw[:size]), nil
}

// dataViewSetValue is SetViewValue (25.3.1.6): the index, then the value
// (ToNumber/ToBigInt, observable), are converted before any buffer check.
func dataViewSetValue(vmi *vm.VM, view vm.Value, args []vm.Value, kind vm.TypedArrayKind) (vm.Value, error) {
	dv := view.AsDataView()
	if dv == nil {
		return vm.Undefined, vmi.NewTypeError("DataView.prototype.set" + kind.Name() + " called on incompatible receiver")
	}
	getIndex, err := toIndexValue(vmi, argOrUndefined(args, 0), "DataView offset")
	if err != nil {
		return vm.Undefined, err
	}
	numeric, err := vmi.TypedArrayToNumeric(kind, argOrUndefined(args, 1))
	if err != nil {
		return vm.Undefined, err
	}
	littleEndian := argOrUndefined(args, 2).IsTruthy()
	if dv.IsOutOfBounds() {
		return vm.Undefined, vmi.NewTypeError("Cannot write to a DataView on a detached or out-of-bounds buffer")
	}
	size := kind.BytesPerElement()
	if getIndex+size > dv.GetByteLength() {
		return vm.Undefined, vmi.NewRangeError("Offset is outside the bounds of the DataView")
	}
	var raw [8]byte
	vm.EncodeElement(kind, raw[:size], numeric)
	if !littleEndian {
		reverseBytes(raw[:size])
	}
	start := dv.GetByteOffset() + getIndex
	copy(dv.GetBufferData().GetData()[start:start+size], raw[:size])
	return vm.Undefined, nil
}

func reverseBytes(b []byte) {
	for i, j := 0, len(b)-1; i < j; i, j = i+1, j-1 {
		b[i], b[j] = b[j], b[i]
	}
}
