package builtins

import (
	"unicode/utf16"

	"github.com/nooga/paserati/pkg/types"
	"github.com/nooga/paserati/pkg/vm"
	"github.com/nooga/paserati/pkg/wtf8"
)

// webClass is a class as Web IDL describes them, such as Headers or Blob. An
// instance is an ordinary object with its state S in an internal slot; the
// members are on the prototype and look for the state behind `this`.
type webClass[S any] struct {
	vmi   *vm.VM
	name  string
	proto *vm.PlainObject
	ctor  vm.Value
}

// newWebClass creates a class whose constructor takes at least required
// arguments and gets the state of the new instance from construct.
func newWebClass[S any](vmi *vm.VM, name string, required int, construct func(args []vm.Value) (S, error)) *webClass[S] {
	c := &webClass[S]{vmi: vmi, name: name, proto: vm.NewObject(vmi.ObjectPrototype).AsPlainObject()}
	c.ctor = vm.NewConstructorWithProps(required, true, name, func(args []vm.Value) (vm.Value, error) {
		newTarget := vmi.GetNewTarget()
		if newTarget.IsUndefined() {
			return vm.Undefined, vmi.NewTypeError("Class constructor " + name + " cannot be invoked without 'new'")
		}
		if len(args) < required {
			return vm.Undefined, vmi.NewTypeError(missingArguments(name+" constructor", required, len(args)))
		}
		state, err := construct(args)
		if err != nil {
			return vm.Undefined, err
		}
		// OrdinaryCreateFromConstructor: a subclass's prototype, else ours.
		proto, err := vmi.GetProperty(newTarget, "prototype")
		if err != nil {
			return vm.Undefined, err
		}
		if !proto.IsObject() {
			proto = c.prototype()
		}
		return webObject(state, proto), nil
	})
	c.ctor.AsNativeFunctionWithProps().Properties.DefineFixedProperty("prototype", c.prototype())
	c.proto.SetOwnNonEnumerable("constructor", c.ctor)
	tagWebObject(c.proto, name)
	return c
}

func (c *webClass[S]) prototype() vm.Value { return vm.NewValueFromPlainObject(c.proto) }

// object creates an instance. It is safe on any goroutine.
func (c *webClass[S]) object(state S) vm.Value { return webObject(state, c.prototype()) }

func webObject(state any, proto vm.Value) vm.Value {
	obj := vm.NewObject(proto)
	obj.AsPlainObject().SetInternalSlots(state)
	return obj
}

// webState returns the state of v if v is an instance of a class with state S.
func webState[S any](v vm.Value) (state S, ok bool) {
	if v.Type() == vm.TypeObject {
		state, ok = v.AsPlainObject().InternalSlots().(S)
	}
	return state, ok
}

func tagWebObject(obj *vm.PlainObject, name string) {
	no, yes := false, true
	obj.DefineOwnPropertyByKey(vm.NewSymbolKey(SymbolToStringTag), vm.NewString(name), &no, &no, &yes)
}

// method defines a method that needs at least required arguments.
func (c *webClass[S]) method(name string, required int, fn func(s S, args []vm.Value) (vm.Value, error)) vm.Value {
	f := vm.NewNativeFunction(required, true, name, func(args []vm.Value) (vm.Value, error) {
		s, ok := webState[S](c.vmi.GetThis())
		if !ok {
			return vm.Undefined, c.vmi.NewTypeError("Illegal invocation")
		}
		if len(args) < required {
			return vm.Undefined, c.vmi.NewTypeError(missingArguments(c.name+"."+name, required, len(args)))
		}
		return fn(s, args)
	})
	yes := true
	c.proto.DefineOwnProperty(name, f, &yes, &yes, &yes)
	return f
}

// promiseMethod defines a method without arguments that returns a promise,
// also when it is called on another object.
func (c *webClass[S]) promiseMethod(name string, fn func(s S) vm.Value) {
	yes := true
	c.proto.DefineOwnProperty(name, vm.NewNativeFunction(0, true, name, func([]vm.Value) (vm.Value, error) {
		s, ok := webState[S](c.vmi.GetThis())
		if !ok {
			return c.vmi.NewRejectedPromise(newTypeErrorValue(c.vmi, "Illegal invocation")), nil
		}
		return fn(s), nil
	}), &yes, &yes, &yes)
}

// getter defines a read-only attribute.
func (c *webClass[S]) getter(name string, fn func(s S) vm.Value) {
	yes := true
	get := vm.NewNativeFunction(0, false, "get "+name, func([]vm.Value) (vm.Value, error) {
		s, ok := webState[S](c.vmi.GetThis())
		if !ok {
			return vm.Undefined, c.vmi.NewTypeError("Illegal invocation")
		}
		return fn(s), nil
	})
	c.proto.DefineAccessorProperty(name, get, true, vm.Undefined, false, &yes, &yes)
}

// static defines a static method.
func (c *webClass[S]) static(name string, required int, fn func(args []vm.Value) (vm.Value, error)) {
	yes := true
	c.ctor.AsNativeFunctionWithProps().Properties.DefineOwnProperty(name, vm.NewNativeFunction(required, true, name, func(args []vm.Value) (vm.Value, error) {
		if len(args) < required {
			return vm.Undefined, c.vmi.NewTypeError(missingArguments(c.name+"."+name, required, len(args)))
		}
		return fn(args)
	}), &yes, &yes, &yes)
}

// pairList is the state of a class that is an iterable of pairs.
type pairList interface {
	pairCount() int
	pairAt(i int) (name, value vm.Value)
}

// pairIterator is the state of an iterator over a pairList. It looks at the
// list anew on each step, so it sees changes made on the way.
type pairIterator struct {
	list  pairList
	class string
	index int
	pick  func(name, value vm.Value) vm.Value
}

// iterable defines keys, values, entries, forEach and [Symbol.iterator].
func (c *webClass[S]) iterable(list func(s S) pairList) {
	vmi := c.vmi
	proto := vm.NewObject(vmi.IteratorPrototype)
	proto.AsPlainObject().SetOwn("next", vm.NewNativeFunction(0, false, "next", func([]vm.Value) (vm.Value, error) {
		it, ok := webState[*pairIterator](vmi.GetThis())
		if !ok || it.class != c.name {
			return vm.Undefined, vmi.NewTypeError("'next' called on an object that does not implement interface " + c.name + " Iterator.")
		}
		if it.index >= it.list.pairCount() {
			return createIterResultObject(vmi, vm.Undefined, true), nil
		}
		it.index++
		return createIterResultObject(vmi, it.pick(it.list.pairAt(it.index-1)), false), nil
	}))
	tagWebObject(proto.AsPlainObject(), c.name+" Iterator")

	iterator := func(name string, pick func(name, value vm.Value) vm.Value) vm.Value {
		return c.method(name, 0, func(s S, _ []vm.Value) (vm.Value, error) {
			return webObject(&pairIterator{list: list(s), class: c.name, pick: pick}, proto), nil
		})
	}
	iterator("keys", func(name, _ vm.Value) vm.Value { return name })
	iterator("values", func(_, value vm.Value) vm.Value { return value })
	entries := iterator("entries", func(name, value vm.Value) vm.Value {
		return vm.NewArrayWithArgs([]vm.Value{name, value})
	})
	yes, no := true, false
	c.proto.DefineOwnPropertyByKey(vm.NewSymbolKey(SymbolIterator), entries, &yes, &no, &yes)

	c.method("forEach", 1, func(s S, args []vm.Value) (vm.Value, error) {
		this := vmi.GetThis()
		if !args[0].IsCallable() {
			return vm.Undefined, vmi.NewTypeError("Failed to execute 'forEach' on '" + c.name + "': parameter 1 is not of type 'Function'.")
		}
		thisArg := vm.Undefined
		if len(args) > 1 {
			thisArg = args[1]
		}
		for i, l := 0, list(s); i < l.pairCount(); i++ {
			name, value := l.pairAt(i)
			if _, err := vmi.Call(args[0], thisArg, []vm.Value{value, name, this}); err != nil {
				return vm.Undefined, err
			}
		}
		return vm.Undefined, nil
	})
}

// withPairMembers adds the types of what iterable defines, whose methods return
// an iteratorType, to the instance
// type t.
func withPairMembers(t *types.ObjectType, value types.Type, iteratorType *types.GenericType) {
	iterator := func(of types.Type) types.Type {
		return types.NewSimpleFunction(nil, types.NewInstantiatedType(iteratorType, []types.Type{of}))
	}
	pair := &types.TupleType{ElementTypes: []types.Type{types.String, value}}
	callback := types.NewSimpleFunction([]types.Type{value, types.String, t}, types.Void)
	t.WithProperty("forEach", types.NewOptionalFunction([]types.Type{callback, types.Any}, types.Void, []bool{false, true})).
		WithProperty("entries", iterator(pair)).
		WithProperty("keys", iterator(types.String)).
		WithProperty("values", iterator(value)).
		WithProperty("__COMPUTED_PROPERTY__", iterator(pair)) // [Symbol.iterator]()
}

// toUSVString converts v to a string without lone surrogates.
func toUSVString(vmi *vm.VM, v vm.Value) (string, error) {
	s, err := getStringValueWithVM(vmi, v)
	if err != nil {
		return "", err
	}
	if wtf8.HasSurrogate(s) {
		s = string(utf16.Decode(vm.StringToUTF16(s)))
	}
	return s, nil
}

// bufferSourceBytes returns a copy of the bytes of an ArrayBuffer or a view
// of one, or false if v is neither.
func bufferSourceBytes(v vm.Value) ([]byte, bool) {
	view := func(buffer vm.BufferData, offset, length int) []byte {
		if buffer == nil || buffer.IsDetached() {
			return nil
		}
		return append([]byte(nil), buffer.GetData()[offset:offset+length]...)
	}
	switch v.Type() {
	case vm.TypeArrayBuffer:
		buffer := v.AsArrayBuffer()
		return view(buffer, 0, len(buffer.GetData())), true
	case vm.TypeTypedArray:
		ta := v.AsTypedArray()
		return view(ta.GetBufferData(), ta.GetByteOffset(), ta.GetByteLength()), true
	case vm.TypeDataView:
		dv := v.AsDataView()
		return view(dv.GetBufferData(), dv.GetByteOffset(), dv.GetByteLength()), true
	}
	return nil, false
}

// newArrayBufferValue creates an ArrayBuffer with a copy of data.
func newArrayBufferValue(data []byte) vm.Value {
	buffer := vm.NewArrayBuffer(len(data))
	copy(buffer.AsArrayBuffer().GetData(), data)
	return buffer
}

// settledPromise is the promise of an operation that is already over.
func settledPromise(vmi *vm.VM, result vm.Value, err error) vm.Value {
	if err != nil {
		return vmi.NewRejectedPromise(errorValueFromGoError(err))
	}
	return vmi.NewResolvedPromise(result)
}
