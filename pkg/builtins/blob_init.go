package builtins

import (
	"strings"

	"github.com/nooga/paserati/pkg/types"
	"github.com/nooga/paserati/pkg/vm"
)

// Priority constant for Blob
const PriorityBlob = 190 // Before fetch

type BlobInitializer struct{}

func (b *BlobInitializer) Name() string {
	return "Blob"
}

func (b *BlobInitializer) Priority() int {
	return PriorityBlob
}

func (b *BlobInitializer) InitTypes(ctx *TypeContext) error {
	// Blob type
	blobType := types.NewObjectType().
		WithProperty("size", types.Number).
		WithProperty("type", types.String).
		WithProperty("arrayBuffer", types.NewSimpleFunction([]types.Type{}, types.Any)). // Returns Promise<ArrayBuffer>
		WithProperty("bytes", types.NewSimpleFunction([]types.Type{}, types.Any)).       // Returns Promise<Uint8Array>
		WithProperty("text", types.NewSimpleFunction([]types.Type{}, types.Any)).        // Returns Promise<string>
		WithProperty("slice", types.NewOptionalFunction([]types.Type{types.Number, types.Number, types.String}, types.Any, []bool{true, true, true})).
		WithProperty("stream", types.NewSimpleFunction([]types.Type{}, types.Any)). // Returns ReadableStream
		WithProperty("constructor", types.Any)                                      // Avoid circular reference, use Any for constructor property

	// BlobPropertyBag type
	blobOptionsType := types.NewObjectType().
		WithOptionalProperty("type", types.String).
		WithOptionalProperty("endings", types.String) // "transparent" | "native"

	// Blob constructor type
	blobConstructorType := types.NewObjectType().
		WithSimpleCallSignature([]types.Type{}, blobType).                           // Blob()
		WithSimpleCallSignature([]types.Type{types.Any}, blobType).                  // Blob(blobParts)
		WithSimpleCallSignature([]types.Type{types.Any, blobOptionsType}, blobType). // Blob(blobParts, options)
		WithProperty("prototype", blobType)

	return ctx.DefineGlobal("Blob", blobConstructorType)
}

func (b *BlobInitializer) InitRuntime(ctx *RuntimeContext) error {
	vmi := ctx.VM
	c := newWebClass(vmi, "Blob", 0, func(args []vm.Value) (*Blob, error) {
		blob := &Blob{}
		if len(args) > 0 && !args[0].IsUndefined() {
			if err := blob.appendParts(vmi, args[0]); err != nil {
				return nil, err
			}
		}
		if len(args) > 1 && isObjectValue(args[1]) {
			mimeType, err := vmi.GetProperty(args[1], "type")
			if err != nil {
				return nil, err
			}
			if !mimeType.IsUndefined() {
				if blob.mimeType, err = blobType(vmi, mimeType); err != nil {
					return nil, err
				}
			}
		}
		return blob, nil
	})
	vmi.CurrentRealm().BlobPrototype = c.prototype()

	c.getter("size", func(blob *Blob) vm.Value { return vm.NumberValue(float64(len(blob.data))) })
	c.getter("type", func(blob *Blob) vm.Value { return vm.NewString(blob.mimeType) })
	c.promiseMethod("arrayBuffer", func(blob *Blob) vm.Value {
		return vmi.NewResolvedPromise(newArrayBufferValue(blob.data))
	})
	c.promiseMethod("bytes", func(blob *Blob) vm.Value {
		return vmi.NewResolvedPromise(bytesToValue(blob.data))
	})
	c.promiseMethod("text", func(blob *Blob) vm.Value {
		return vmi.NewResolvedPromise(vm.NewString(decodeUTF8(blob.data)))
	})
	c.method("slice", 0, func(blob *Blob, args []vm.Value) (vm.Value, error) {
		size := float64(len(blob.data))
		// position is the byte that argument i points at, from the end if it
		// is negative.
		position := func(i int, byDefault float64) (float64, error) {
			if i >= len(args) || args[i].IsUndefined() {
				return byDefault, nil
			}
			n, err := toIntegerOrInfinityFloat(vmi, args[i])
			if n < 0 {
				n += size
			}
			return max(0, min(n, size)), err
		}
		start, err := position(0, 0)
		if err != nil {
			return vm.Undefined, err
		}
		end, err := position(1, size)
		if err != nil {
			return vm.Undefined, err
		}
		part := &Blob{data: blob.data[int(start):int(max(start, end))]}
		if len(args) > 2 && !args[2].IsUndefined() {
			if part.mimeType, err = blobType(vmi, args[2]); err != nil {
				return vm.Undefined, err
			}
		}
		return c.object(part), nil
	})
	// The stream has all bytes from the start: a Blob's data never arrives
	// bit by bit (#205).
	c.method("stream", 0, func(blob *Blob, _ []vm.Value) (vm.Value, error) {
		stream, controller := NewHostFedReadableStream(vmi)
		if len(blob.data) > 0 {
			controller.EnqueueBytes(blob.data)
		}
		controller.Close()
		return stream, nil
	})

	return ctx.DefineGlobal("Blob", c.ctor)
}

// NewBlobValue creates a Blob of the current realm.
func NewBlobValue(vmInstance *vm.VM, data []byte, mimeType string) vm.Value {
	return webObject(&Blob{data: data, mimeType: mimeType}, vmInstance.CurrentRealm().BlobPrototype)
}

// Blob represents binary data with a MIME type. The data never changes.
type Blob struct {
	data     []byte
	mimeType string
}

// appendParts appends the bytes of each part in the iterable parts.
func (b *Blob) appendParts(vmi *vm.VM, parts vm.Value) error {
	method := vm.Undefined
	if isObjectValue(parts) {
		var err error
		if method, err = getIteratorMethod(vmi, parts); err != nil {
			return err
		}
	}
	if method.IsUndefined() {
		return vmi.NewTypeError("Blob constructor: Argument 1 cannot be converted to a sequence.")
	}
	list, err := iterableToList(vmi, parts, method)
	if err != nil {
		return err
	}
	for _, part := range list {
		if data, ok := bufferSourceBytes(part); ok {
			b.data = append(b.data, data...)
		} else if blob, ok := webState[*Blob](part); ok {
			b.data = append(b.data, blob.data...)
		} else {
			s, err := toUSVString(vmi, part)
			if err != nil {
				return err
			}
			b.data = append(b.data, s...)
		}
	}
	return nil
}

// blobType converts v to the type of a Blob: lower-case ASCII, or "".
func blobType(vmi *vm.VM, v vm.Value) (string, error) {
	s, err := getStringValueWithVM(vmi, v)
	if err != nil {
		return "", err
	}
	for i := range len(s) {
		if s[i] < 0x20 || s[i] > 0x7E {
			return "", nil
		}
	}
	return strings.ToLower(s), nil
}
