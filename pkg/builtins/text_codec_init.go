package builtins

import (
	"unicode/utf16"
	"unicode/utf8"

	"github.com/nooga/paserati/pkg/types"
	"github.com/nooga/paserati/pkg/vm"
)

// TextEncoderInitializer implements TextEncoder constructor and prototype
type TextEncoderInitializer struct{}

func (t *TextEncoderInitializer) Name() string  { return "TextEncoder" }
func (t *TextEncoderInitializer) Priority() int { return 425 } // After Uint8Array (420)

func (t *TextEncoderInitializer) InitTypes(ctx *TypeContext) error {
	// Get the actual Uint8Array instance type for encode() return
	var encodeReturnType types.Type = types.Any
	if uint8ArrayCtor, ok := ctx.GetType("Uint8Array"); ok {
		if objType, ok2 := uint8ArrayCtor.(*types.ObjectType); ok2 {
			// Use the constructor's call signature return type (the instance type)
			if len(objType.CallSigs()) > 0 && objType.CallSigs()[0].ReturnType != nil {
				encodeReturnType = objType.CallSigs()[0].ReturnType
			}
		}
	}

	// TextEncoder.prototype type
	protoType := types.NewObjectType().
		WithProperty("encoding", types.String).
		WithProperty("encode", types.NewOptionalFunction([]types.Type{types.String}, encodeReturnType, []bool{true})).
		WithProperty("encodeInto", types.NewSimpleFunction([]types.Type{types.String, types.Any}, types.NewObjectType().
			WithProperty("read", types.Number).
			WithProperty("written", types.Number)))

	// TextEncoder constructor type
	ctorType := types.NewObjectType().
		WithSimpleCallSignature([]types.Type{}, protoType).
		WithSimpleConstructSignature([]types.Type{}, protoType).
		WithProperty("prototype", protoType)

	return ctx.DefineGlobal("TextEncoder", ctorType)
}

func (t *TextEncoderInitializer) InitRuntime(ctx *RuntimeContext) error {
	vmInstance := ctx.VM

	encoderProto := vm.NewObject(vmInstance.ObjectPrototype).AsPlainObject()
	encoderProto.SetOwnNonEnumerable("encoding", vm.NewString("utf-8"))

	encoderProto.SetOwnNonEnumerable("encode", vm.NewNativeFunction(1, false, "encode", func(args []vm.Value) (vm.Value, error) {
		input := "" // encode(optional USVString input = ""): undefined is no input
		if len(args) > 0 && !args[0].IsUndefined() {
			var err error
			if input, err = toUSVString(vmInstance, args[0]); err != nil {
				return vm.Undefined, err
			}
		}
		data := []byte(input)
		// Per spec, TextEncoder.prototype.encode() returns a real Uint8Array,
		// not a plain array of byte values - callers routinely branch on
		// .byteLength (e.g. undici's extractBody guards enqueue() with
		// `if (buffer.byteLength)`), which is undefined (falsy) on a plain
		// Array and silently drops/hangs every such stream (#393).
		bufVal := vm.NewArrayBuffer(len(data))
		backing := bufVal.AsArrayBuffer()
		copy(backing.GetData(), data)
		return vm.NewTypedArray(vm.TypedArrayUint8, backing, 0, -1), nil
	}))

	encoderProto.SetOwnNonEnumerable("encodeInto", vm.NewNativeFunction(2, false, "encodeInto", func(args []vm.Value) (vm.Value, error) {
		if len(args) < 2 {
			return vm.Undefined, vmInstance.NewTypeError("TextEncoder.encodeInto requires 2 arguments")
		}
		source, err := getStringValueWithVM(vmInstance, args[0])
		if err != nil {
			return vm.Undefined, err
		}
		if args[1].Type() != vm.TypeTypedArray || args[1].AsTypedArray().GetElementType() != vm.TypedArrayUint8 {
			return vm.Undefined, vmInstance.NewTypeError("The \"dest\" argument must be an instance of Uint8Array.")
		}
		var dest []byte
		if ta := args[1].AsTypedArray(); !ta.GetBufferData().IsDetached() {
			dest = ta.GetBufferData().GetData()[ta.GetByteOffset():][:ta.GetByteLength()]
		}
		read, written := encodeUTF8Into(dest, vm.StringToUTF16(source))
		result := vm.NewObject(vmInstance.ObjectPrototype).AsPlainObject()
		result.SetOwn("read", vm.NumberValue(float64(read)))
		result.SetOwn("written", vm.NumberValue(float64(written)))
		return vm.NewValueFromPlainObject(result), nil
	}))

	ctor := vm.NewNativeFunction(0, true, "TextEncoder", func(args []vm.Value) (vm.Value, error) {
		inst := vm.NewObject(vm.NewValueFromPlainObject(encoderProto))
		return inst, nil
	})

	if ctor.Type() == vm.TypeNativeFunction {
		nf := ctor.AsNativeFunction()
		withProps := vm.NewConstructorWithProps(nf.Arity, nf.Variadic, nf.Name, nf.Fn)
		ctorProps := withProps.AsNativeFunctionWithProps()
		ctorProps.Properties.DefineFixedProperty("prototype", vm.NewValueFromPlainObject(encoderProto))
		encoderProto.SetOwnNonEnumerable("constructor", withProps)
		return ctx.DefineGlobal("TextEncoder", withProps)
	}

	return ctx.DefineGlobal("TextEncoder", ctor)
}

// encodeUTF8Into writes as many whole characters of units to dest as fit, a lone
// surrogate as U+FFFD. It returns the code units read and the bytes written.
func encodeUTF8Into(dest []byte, units []uint16) (read, written int) {
	for read < len(units) {
		r, size := rune(units[read]), 1
		if utf16.IsSurrogate(r) {
			pair := rune(utf8.RuneError)
			if read+1 < len(units) {
				pair = utf16.DecodeRune(r, rune(units[read+1]))
			}
			if r = pair; r != utf8.RuneError {
				size = 2
			}
		}
		if written+utf8.RuneLen(r) > len(dest) {
			break
		}
		written += utf8.EncodeRune(dest[written:], r)
		read += size
	}
	return read, written
}

// TextDecoderInitializer implements TextDecoder constructor and prototype
type TextDecoderInitializer struct{}

func (t *TextDecoderInitializer) Name() string  { return "TextDecoder" }
func (t *TextDecoderInitializer) Priority() int { return 425 } // After Uint8Array (420)

func (t *TextDecoderInitializer) InitTypes(ctx *TypeContext) error {
	// TextDecoder.prototype type
	protoType := types.NewObjectType().
		WithProperty("encoding", types.String).
		WithProperty("fatal", types.Boolean).
		WithProperty("ignoreBOM", types.Boolean).
		// decode(input?: AllowSharedBufferSource, options?: TextDecodeOptions)
		// FIXME: the runtime ignores options.stream (a multi-byte sequence
		// split across chunks is not carried over).
		WithProperty("decode", types.NewFunctionType(&types.Signature{
			ParameterNames: []string{"input", "options"},
			ParameterTypes: []types.Type{types.Any, types.NewObjectType().WithOptionalProperty("stream", types.Boolean)},
			ReturnType:     types.String,
			OptionalParams: []bool{true, true},
		}))

	// new TextDecoder(label?: string, options?: TextDecoderOptions)
	decoderOptions := types.NewObjectType().
		WithOptionalProperty("fatal", types.Boolean).
		WithOptionalProperty("ignoreBOM", types.Boolean)
	ctorType := types.NewObjectType().
		WithSimpleCallSignature([]types.Type{}, protoType).
		WithSimpleCallSignature([]types.Type{types.String}, protoType).
		WithSimpleConstructSignature([]types.Type{}, protoType).
		WithSimpleConstructSignature([]types.Type{types.String}, protoType).
		WithSimpleConstructSignature([]types.Type{types.String, decoderOptions}, protoType).
		WithProperty("prototype", protoType)

	return ctx.DefineGlobal("TextDecoder", ctorType)
}

func (t *TextDecoderInitializer) InitRuntime(ctx *RuntimeContext) error {
	vmInstance := ctx.VM

	decoderProto := vm.NewObject(vmInstance.ObjectPrototype).AsPlainObject()
	decoderProto.SetOwnNonEnumerable("encoding", vm.NewString("utf-8"))
	decoderProto.SetOwnNonEnumerable("fatal", vm.BooleanValue(false))
	decoderProto.SetOwnNonEnumerable("ignoreBOM", vm.BooleanValue(false))

	decoderProto.SetOwnNonEnumerable("decode", vm.NewNativeFunction(1, false, "decode", func(args []vm.Value) (vm.Value, error) {
		// input is a WebIDL optional BufferSource with no explicit default -
		// per the WHATWG WebIDL ECMAScript binding, an omitted argument and
		// one explicitly passed as `undefined` are equivalent for such a
		// parameter (unlike an ECMA-262 native whose spec text says "if X is
		// not present", e.g. Array.prototype.reduce's initialValue - see
		// arguments_length_optional_params.ts for that distinction), so
		// `decoder.decode(undefined)` must return "" exactly like
		// `decoder.decode()` does, not stringify the value to "undefined".
		if len(args) == 0 || args[0].IsUndefined() {
			return vm.NewString(""), nil
		}
		input := args[0]
		switch input.Type() {
		case vm.TypeTypedArray:
			// A real Uint8Array (or any other TypedArray view) - the case that
			// matters most, since every ReadableStream/fetch body chunk is one
			// (#212). Per spec, decode() treats the input as a raw byte range:
			// the view's byteOffset/byteLength window into its backing buffer,
			// regardless of the view's element kind.
			ta := input.AsTypedArray()
			raw := ta.GetBufferData().GetData()
			start := ta.GetByteOffset()
			end := start + ta.GetByteLength()
			if start > len(raw) {
				start = len(raw)
			}
			if end > len(raw) {
				end = len(raw)
			}
			if start > end {
				start = end
			}
			return vm.NewString(string(raw[start:end])), nil
		case vm.TypeDataView:
			// Another ArrayBufferView (#581): same byteOffset/byteLength window.
			dv := input.AsDataView()
			raw := dv.GetBufferData().GetData()
			start := dv.GetByteOffset()
			end := start + dv.GetByteLength()
			if end > len(raw) {
				end = len(raw)
			}
			if start > end {
				start = end
			}
			return vm.NewString(string(raw[start:end])), nil
		case vm.TypeArrayBuffer:
			ab := input.AsArrayBuffer()
			return vm.NewString(string(ab.GetData())), nil
		case vm.TypeArray:
			// Not a real BufferSource. TextEncoder.encode() no longer returns
			// one of these (#393 - it returns a real Uint8Array now), but
			// decode() stays lenient for any other plain array of byte values
			// a caller might hand it.
			arrObj := input.AsArray()
			bytes := make([]byte, arrObj.Length())
			for i := 0; i < arrObj.Length(); i++ {
				val := arrObj.Get(i)
				bytes[i] = byte(val.ToFloat())
			}
			return vm.NewString(string(bytes)), nil
		case vm.TypeSharedArrayBuffer:
			return vm.NewString(string(input.AsSharedArrayBuffer().GetData())), nil
		default:
			return vm.Undefined, vmInstance.NewTypeError("The \"input\" argument must be an ArrayBuffer, a SharedArrayBuffer or a view of one.")
		}
	}))

	ctor := vm.NewNativeFunction(0, true, "TextDecoder", func(args []vm.Value) (vm.Value, error) {
		inst := vm.NewObject(vm.NewValueFromPlainObject(decoderProto)).AsPlainObject()
		encoding := "utf-8"
		if len(args) > 0 && args[0].Type() != vm.TypeUndefined {
			label, err := getStringValueWithVM(vmInstance, args[0])
			if err != nil {
				return vm.Undefined, err
			}
			encoding = label
		}
		inst.SetOwn("encoding", vm.NewString(encoding))
		inst.SetOwn("fatal", vm.BooleanValue(false))
		inst.SetOwn("ignoreBOM", vm.BooleanValue(false))
		return vm.NewValueFromPlainObject(inst), nil
	})

	if ctor.Type() == vm.TypeNativeFunction {
		nf := ctor.AsNativeFunction()
		withProps := vm.NewConstructorWithProps(nf.Arity, nf.Variadic, nf.Name, nf.Fn)
		ctorProps := withProps.AsNativeFunctionWithProps()
		ctorProps.Properties.DefineFixedProperty("prototype", vm.NewValueFromPlainObject(decoderProto))
		decoderProto.SetOwnNonEnumerable("constructor", withProps)
		return ctx.DefineGlobal("TextDecoder", withProps)
	}

	return ctx.DefineGlobal("TextDecoder", ctor)
}
