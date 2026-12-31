package builtins

import (
	"encoding/base64"
	"encoding/hex"

	"github.com/nooga/paserati/pkg/types"
	"github.com/nooga/paserati/pkg/vm"
)

type Uint8ArrayInitializer struct{}

func (u *Uint8ArrayInitializer) Name() string {
	return "Uint8Array"
}

func (u *Uint8ArrayInitializer) Priority() int {
	return 420 // After ArrayBuffer
}

func (u *Uint8ArrayInitializer) InitTypes(ctx *TypeContext) error {
	// Create Uint8Array.prototype type
	uint8ArrayProtoType := typedArrayInstanceType(ctx, types.Number).
		WithProperty("toBase64", types.NewOptionalFunction([]types.Type{types.Any}, types.String, []bool{true})).
		WithProperty("toHex", types.NewSimpleFunction([]types.Type{}, types.String)).
		WithProperty("setFromBase64", types.NewOptionalFunction([]types.Type{types.String, types.Any}, types.Any, []bool{false, true})).
		WithProperty("setFromHex", types.NewSimpleFunction([]types.Type{types.String}, types.Any))

	// Create Uint8Array constructor type with multiple overloads
	uint8ArrayCtorType := types.NewObjectType().
		WithSimpleCallSignature([]types.Type{types.Number}, uint8ArrayProtoType).                                // Uint8Array(length)
		WithSimpleCallSignature([]types.Type{types.Any}, uint8ArrayProtoType).                                   // Uint8Array(buffer, byteOffset?, length?)
		WithSimpleCallSignature([]types.Type{&types.ArrayType{ElementType: types.Number}}, uint8ArrayProtoType). // Uint8Array(array)
		WithProperty("BYTES_PER_ELEMENT", types.Number).
		WithProperty("from", types.NewOptionalFunction([]types.Type{types.Any, types.Any, types.Any}, uint8ArrayProtoType, []bool{false, true, true})).
		WithProperty("fromBase64", types.NewOptionalFunction([]types.Type{types.String, types.Any}, uint8ArrayProtoType, []bool{false, true})).
		WithProperty("fromHex", types.NewSimpleFunction([]types.Type{types.String}, uint8ArrayProtoType)).
		WithProperty("of", types.NewVariadicFunction([]types.Type{}, uint8ArrayProtoType, &types.ArrayType{ElementType: types.Any})).
		WithProperty("prototype", uint8ArrayProtoType)

	return ctx.DefineGlobal("Uint8Array", uint8ArrayCtorType)
}

func (u *Uint8ArrayInitializer) InitRuntime(ctx *RuntimeContext) error {
	vmInstance := ctx.VM

	// Create Uint8Array.prototype inheriting from TypedArray.prototype
	uint8ArrayProto := vm.NewObject(vmInstance.TypedArrayPrototype).AsPlainObject()

	// Set up prototype properties with correct descriptors (BYTES_PER_ELEMENT, buffer, byteLength, byteOffset, length)
	SetupTypedArrayPrototypeProperties(uint8ArrayProto, vmInstance, 1)
	// Note: set, fill, subarray, slice, and Symbol.toStringTag are inherited from %TypedArray%.prototype

	uint8ArrayProto.SetOwnNonEnumerable("toBase64", vm.NewNativeFunction(0, false, "toBase64", func(args []vm.Value) (vm.Value, error) {
		return finishNative(uint8ToBase64(vmInstance, vmInstance.GetThis(), argOrUndefined(args, 0)))
	}))
	uint8ArrayProto.SetOwnNonEnumerable("toHex", vm.NewNativeFunction(0, false, "toHex", func(args []vm.Value) (vm.Value, error) {
		ta, err := validateUint8Array(vmInstance, vmInstance.GetThis())
		if err != nil {
			return vm.Undefined, err
		}
		data, err := uint8ArrayBytes(vmInstance, ta)
		if err != nil {
			return vm.Undefined, err
		}
		return vm.NewString(hex.EncodeToString(data)), nil
	}))
	uint8ArrayProto.SetOwnNonEnumerable("setFromBase64", vm.NewNativeFunction(1, false, "setFromBase64", func(args []vm.Value) (vm.Value, error) {
		return finishNative(uint8SetFromBase64(vmInstance, vmInstance.GetThis(), argOrUndefined(args, 0), argOrUndefined(args, 1)))
	}))
	uint8ArrayProto.SetOwnNonEnumerable("setFromHex", vm.NewNativeFunction(1, false, "setFromHex", func(args []vm.Value) (vm.Value, error) {
		ta, err := validateUint8Array(vmInstance, vmInstance.GetThis())
		if err != nil {
			return vm.Undefined, err
		}
		str := argOrUndefined(args, 0)
		if str.Type() != vm.TypeString {
			return vm.Undefined, vmInstance.NewTypeError("setFromHex requires a string argument")
		}
		if ta.IsOutOfBounds() {
			return vm.Undefined, vmInstance.NewTypeError("Cannot perform setFromHex on an out-of-bounds TypedArray")
		}
		read, bytes, ok := fromHex(str.ToString(), ta.GetLength())
		copy(ta.GetBufferData().GetData()[ta.GetByteOffset():], bytes)
		if !ok {
			return vm.Undefined, vmInstance.NewSyntaxError("Invalid hex string")
		}
		return readWrittenResult(vmInstance, read, len(bytes)), nil
	}))

	// Create Uint8Array constructor (length is 3 per ECMAScript spec)
	uint8EK := TypedArrayElementKind{Kind: vm.TypedArrayUint8, ElementSize: 1}
	ctorWithProps := vm.NewConstructorWithProps(3, true, "Uint8Array", NumericTypedArrayCtorBody(vmInstance, uint8EK))

	// Set up constructor properties with correct descriptors (BYTES_PER_ELEMENT, prototype)
	SetupTypedArrayConstructorProperties(ctorWithProps, uint8ArrayProto, 1)

	ctorWithProps.AsNativeFunctionWithProps().Properties.SetOwnNonEnumerable("fromBase64", vm.NewNativeFunction(1, false, "fromBase64", func(args []vm.Value) (vm.Value, error) {
		str := argOrUndefined(args, 0)
		if str.Type() != vm.TypeString {
			return vm.Undefined, vmInstance.NewTypeError("fromBase64 requires a string argument")
		}
		alphabet, lastChunk, err := base64Options(vmInstance, argOrUndefined(args, 1), true)
		if err != nil {
			return finishNative(vm.Undefined, err)
		}
		_, bytes, msg := fromBase64(str.ToString(), alphabet == "base64url", lastChunk, maxSafeIntegerInt)
		if msg != "" {
			return vm.Undefined, vmInstance.NewSyntaxError(msg)
		}
		return newUint8ArrayFromBytes(bytes), nil
	}))
	ctorWithProps.AsNativeFunctionWithProps().Properties.SetOwnNonEnumerable("fromHex", vm.NewNativeFunction(1, false, "fromHex", func(args []vm.Value) (vm.Value, error) {
		str := argOrUndefined(args, 0)
		if str.Type() != vm.TypeString {
			return vm.Undefined, vmInstance.NewTypeError("fromHex requires a string argument")
		}
		_, bytes, ok := fromHex(str.ToString(), maxSafeIntegerInt)
		if !ok {
			return vm.Undefined, vmInstance.NewSyntaxError("Invalid hex string")
		}
		return newUint8ArrayFromBytes(bytes), nil
	}))

	// Set constructor property on prototype
	uint8ArrayProto.SetOwnNonEnumerable("constructor", ctorWithProps)

	// Set the constructor's [[Prototype]] to TypedArray (for proper inheritance chain)
	// This makes Object.getPrototypeOf(Uint8Array) === TypedArray
	ctorWithProps.AsNativeFunctionWithProps().Properties.SetPrototype(vmInstance.TypedArrayConstructor)

	// Set Uint8Array prototype in VM
	vmInstance.Uint8ArrayPrototype = vm.NewValueFromPlainObject(uint8ArrayProto)

	// Register Uint8Array constructor as global
	return ctx.DefineGlobal("Uint8Array", ctorWithProps)
}

const maxSafeIntegerInt = 1<<53 - 1

// validateUint8Array is ValidateUint8Array.
func validateUint8Array(vmi *vm.VM, v vm.Value) (*vm.TypedArrayObject, error) {
	ta := v.AsTypedArray()
	if ta == nil || ta.GetElementType() != vm.TypedArrayUint8 {
		return nil, vmi.NewTypeError("receiver is not a Uint8Array")
	}
	return ta, nil
}

// uint8ArrayBytes is GetUint8ArrayBytes: a copy of the view's bytes.
func uint8ArrayBytes(vmi *vm.VM, ta *vm.TypedArrayObject) ([]byte, error) {
	if ta.IsOutOfBounds() {
		return nil, vmi.NewTypeError("TypedArray is detached or out of bounds")
	}
	off := ta.GetByteOffset()
	return append([]byte(nil), ta.GetBufferData().GetData()[off:off+ta.GetLength()]...), nil
}

func newUint8ArrayFromBytes(bytes []byte) vm.Value {
	values := make([]vm.Value, len(bytes))
	for i, b := range bytes {
		values[i] = vm.NumberValue(float64(b))
	}
	return vm.NewTypedArray(vm.TypedArrayUint8, values, 0, 0)
}

func readWrittenResult(vmi *vm.VM, read, written int) vm.Value {
	obj := vm.NewObject(vmi.ObjectPrototype).AsPlainObject()
	obj.SetOwn("read", vm.NumberValue(float64(read)))
	obj.SetOwn("written", vm.NumberValue(float64(written)))
	return vm.NewValueFromPlainObject(obj)
}

// getOptionsObject is GetOptionsObject: undefined means no options.
func getOptionsObject(vmi *vm.VM, v vm.Value) (vm.Value, bool, error) {
	if v.IsUndefined() {
		return vm.Undefined, false, nil
	}
	if !isObjectValue(v) {
		return vm.Undefined, false, vmi.NewTypeError("options must be an object")
	}
	return v, true, nil
}

// base64Options reads alphabet and, when withLastChunk, lastChunkHandling.
func base64Options(vmi *vm.VM, optsArg vm.Value, withLastChunk bool) (string, string, error) {
	opts, ok, err := getOptionsObject(vmi, optsArg)
	if err != nil {
		return "", "", err
	}
	alphabet, lastChunk := "base64", "loose"
	if !ok {
		return alphabet, lastChunk, nil
	}
	a, err := vmi.GetProperty(opts, "alphabet")
	if err != nil {
		return "", "", err
	}
	if !a.IsUndefined() {
		if a.Type() != vm.TypeString || (a.ToString() != "base64" && a.ToString() != "base64url") {
			return "", "", vmi.NewTypeError("alphabet must be \"base64\" or \"base64url\"")
		}
		alphabet = a.ToString()
	}
	if withLastChunk {
		l, err := vmi.GetProperty(opts, "lastChunkHandling")
		if err != nil {
			return "", "", err
		}
		if !l.IsUndefined() {
			ls := l.ToString()
			if l.Type() != vm.TypeString || (ls != "loose" && ls != "strict" && ls != "stop-before-partial") {
				return "", "", vmi.NewTypeError("lastChunkHandling must be \"loose\", \"strict\" or \"stop-before-partial\"")
			}
			lastChunk = ls
		}
	}
	return alphabet, lastChunk, nil
}

func uint8ToBase64(vmi *vm.VM, this, optsArg vm.Value) (vm.Value, error) {
	ta, err := validateUint8Array(vmi, this)
	if err != nil {
		return vm.Undefined, err
	}
	alphabet, _, err := base64Options(vmi, optsArg, false)
	if err != nil {
		return vm.Undefined, err
	}
	omitPadding := false
	if opts, ok, _ := getOptionsObject(vmi, optsArg); ok {
		o, err := vmi.GetProperty(opts, "omitPadding")
		if err != nil {
			return vm.Undefined, err
		}
		omitPadding = o.IsTruthy()
	}
	data, err := uint8ArrayBytes(vmi, ta)
	if err != nil {
		return vm.Undefined, err
	}
	enc := base64.StdEncoding
	if alphabet == "base64url" {
		enc = base64.URLEncoding
	}
	if omitPadding {
		enc = enc.WithPadding(base64.NoPadding)
	}
	return vm.NewString(enc.EncodeToString(data)), nil
}

func uint8SetFromBase64(vmi *vm.VM, this, str, optsArg vm.Value) (vm.Value, error) {
	ta, err := validateUint8Array(vmi, this)
	if err != nil {
		return vm.Undefined, err
	}
	if str.Type() != vm.TypeString {
		return vm.Undefined, vmi.NewTypeError("setFromBase64 requires a string argument")
	}
	alphabet, lastChunk, err := base64Options(vmi, optsArg, true)
	if err != nil {
		return vm.Undefined, err
	}
	if ta.IsOutOfBounds() {
		return vm.Undefined, vmi.NewTypeError("Cannot perform setFromBase64 on an out-of-bounds TypedArray")
	}
	read, bytes, msg := fromBase64(str.ToString(), alphabet == "base64url", lastChunk, ta.GetLength())
	copy(ta.GetBufferData().GetData()[ta.GetByteOffset():], bytes)
	if msg != "" {
		return vm.Undefined, vmi.NewSyntaxError(msg)
	}
	return readWrittenResult(vmi, read, len(bytes)), nil
}

func isBase64Whitespace(c byte) bool {
	return c == 0x09 || c == 0x0A || c == 0x0C || c == 0x0D || c == 0x20
}

func skipBase64Whitespace(s string, i int) int {
	for i < len(s) && isBase64Whitespace(s[i]) {
		i++
	}
	return i
}

// decodeBase64Chunk decodes a chunk of 2 to 4 standard-alphabet characters;
// with throwOnExtraBits a partial chunk's unused bits must be zero.
func decodeBase64Chunk(chunk string, throwOnExtraBits bool) ([]byte, bool) {
	n := len(chunk)
	padded := chunk + "AAAA"[:4-n]
	out, err := base64.StdEncoding.DecodeString(padded)
	if err != nil {
		return nil, false
	}
	keep := n * 6 / 8
	if throwOnExtraBits && n < 4 && out[keep] != 0 {
		return nil, false
	}
	return out[:keep], true
}

// fromBase64 is FromBase64: it decodes at most maxLength bytes and returns
// how many characters it consumed, the bytes, and an error message ("" for
// none). The bytes decoded before an error are returned too.
func fromBase64(s string, url bool, lastChunk string, maxLength int) (int, []byte, string) {
	const bad = "Invalid base64 string"
	if maxLength == 0 {
		return 0, nil, ""
	}
	read := 0
	var bytes []byte
	chunk := make([]byte, 0, 4)
	index, length := 0, len(s)
	for {
		index = skipBase64Whitespace(s, index)
		if index == length {
			if len(chunk) > 0 {
				switch lastChunk {
				case "stop-before-partial":
					return read, bytes, ""
				case "loose":
					if len(chunk) == 1 {
						return read, bytes, bad
					}
					b, ok := decodeBase64Chunk(string(chunk), false)
					if !ok {
						return read, bytes, bad
					}
					bytes = append(bytes, b...)
				default:
					return read, bytes, bad
				}
			}
			return length, bytes, ""
		}
		c := s[index]
		index++
		if c == '=' {
			if len(chunk) < 2 {
				return read, bytes, bad
			}
			index = skipBase64Whitespace(s, index)
			if len(chunk) == 2 {
				if index == length {
					if lastChunk == "stop-before-partial" {
						return read, bytes, ""
					}
					return read, bytes, bad
				}
				if s[index] == '=' {
					index = skipBase64Whitespace(s, index+1)
				}
			}
			if index < length {
				return read, bytes, bad
			}
			b, ok := decodeBase64Chunk(string(chunk), lastChunk == "strict")
			if !ok {
				return read, bytes, bad
			}
			return length, append(bytes, b...), ""
		}
		if url {
			switch c {
			case '+', '/':
				return read, bytes, bad
			case '-':
				c = '+'
			case '_':
				c = '/'
			}
		}
		if !(c >= 'A' && c <= 'Z' || c >= 'a' && c <= 'z' || c >= '0' && c <= '9' || c == '+' || c == '/') {
			return read, bytes, bad
		}
		remaining := maxLength - len(bytes)
		if remaining == 1 && len(chunk) == 2 || remaining == 2 && len(chunk) == 3 {
			return read, bytes, ""
		}
		chunk = append(chunk, c)
		if len(chunk) == 4 {
			b, _ := decodeBase64Chunk(string(chunk), false)
			bytes = append(bytes, b...)
			chunk = chunk[:0]
			read = index
			if len(bytes) == maxLength {
				return read, bytes, ""
			}
		}
	}
}

// fromHex is FromHex: it decodes at most maxLength bytes; ok is false on
// a syntax error, with the bytes decoded before it.
func fromHex(s string, maxLength int) (int, []byte, bool) {
	if vm.UTF16Length(s)%2 != 0 { // the length is in code units
		return 0, nil, false
	}
	var bytes []byte
	read := 0
	for read < len(s) && len(bytes) < maxLength {
		b, err := hex.DecodeString(s[read : read+2])
		if err != nil {
			return read, bytes, false
		}
		read += 2
		bytes = append(bytes, b[0])
	}
	return read, bytes, true
}
