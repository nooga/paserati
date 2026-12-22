package builtins

import (
	"fmt"
	"net/http"
	"sort"
	"strings"

	"github.com/nooga/paserati/pkg/types"
	"github.com/nooga/paserati/pkg/vm"
)

// The Headers class of the Fetch standard (https://fetch.spec.whatwg.org/#headers-class).

// FetchHeaders is a header list. Names are kept in Go's canonical form, which
// makes them case-insensitive, and are seen in lower case by scripts.
type FetchHeaders struct {
	headers http.Header
	// immutable is the header list's guard: the headers of a response from
	// the network cannot be changed.
	immutable bool
	// sorted caches sortAndCombine until the next change.
	sorted [][2]string
}

func newFetchHeaders() *FetchHeaders {
	return &FetchHeaders{headers: make(http.Header)}
}

// clone copies h without its guard.
func (h *FetchHeaders) clone() *FetchHeaders {
	return &FetchHeaders{headers: h.headers.Clone()}
}

// headersFromWire is the header list of a received message. Header values
// are bytes, which scripts see as the characters U+0000 to U+00FF.
func headersFromWire(received http.Header) *FetchHeaders {
	h := newFetchHeaders()
	for name, values := range received {
		for _, value := range values {
			h.append(name, latin1ToString(value))
		}
	}
	return h
}

// wire is the header list to send.
func (h *FetchHeaders) wire() http.Header {
	out := h.headers.Clone()
	for _, values := range out {
		for i, value := range values {
			values[i] = stringToLatin1(value)
		}
	}
	return out
}

func latin1ToString(s string) string {
	if isASCII(s) {
		return s
	}
	runes := make([]rune, len(s))
	for i := range len(s) {
		runes[i] = rune(s[i])
	}
	return string(runes)
}

// stringToLatin1 encodes a string known to have no character above U+00FF.
func stringToLatin1(s string) string {
	if isASCII(s) {
		return s
	}
	out := make([]byte, 0, len(s))
	for _, r := range s {
		out = append(out, byte(r))
	}
	return string(out)
}

func (h *FetchHeaders) append(name, value string) {
	h.headers.Add(name, value)
	h.sorted = nil
}

func (h *FetchHeaders) set(name, value string) {
	h.headers.Set(name, value)
	h.sorted = nil
}

func (h *FetchHeaders) delete(name string) {
	h.headers.Del(name)
	h.sorted = nil
}

// get returns the values of name, combined.
func (h *FetchHeaders) get(name string) (string, bool) {
	values := h.headers.Values(name)
	return strings.Join(values, ", "), len(values) > 0
}

// sortAndCombine is the list as iteration shows it: sorted by name, with one
// entry per name, except that each Set-Cookie has its own.
func (h *FetchHeaders) sortAndCombine() [][2]string {
	if h.sorted != nil {
		return h.sorted
	}
	out := make([][2]string, 0, len(h.headers))
	for name, values := range h.headers {
		lower := strings.ToLower(name)
		if lower == "set-cookie" {
			for _, value := range values {
				out = append(out, [2]string{lower, value})
			}
		} else if len(values) > 0 {
			out = append(out, [2]string{lower, strings.Join(values, ", ")})
		}
	}
	sort.SliceStable(out, func(i, j int) bool { return out[i][0] < out[j][0] })
	h.sorted = out
	return out
}

// toByteString converts v to a string whose characters are all bytes.
func toByteString(vmi *vm.VM, v vm.Value) (string, error) {
	s, err := getStringValueWithVM(vmi, v)
	if err != nil {
		return "", err
	}
	if !isASCII(s) {
		for i, unit := range vm.StringToUTF16(s) {
			if unit > 0xFF {
				return "", vmi.NewTypeError(fmt.Sprintf("Cannot convert argument to a ByteString because the character at index %d has a value of %d which is greater than 255.", i, unit))
			}
		}
	}
	return s, nil
}

// headerName converts v to a header name; method is named in the error.
func headerName(vmi *vm.VM, method string, v vm.Value) (string, error) {
	name, err := toByteString(vmi, v)
	if err != nil {
		return "", err
	}
	if !isHTTPToken(name) {
		return "", vmi.NewTypeError(fmt.Sprintf("Headers.%s: \"%s\" is an invalid header name.", method, name))
	}
	return name, nil
}

// headerValue converts v to a header value without the whitespace around it.
func headerValue(vmi *vm.VM, method string, v vm.Value) (string, error) {
	value, err := toByteString(vmi, v)
	if err != nil {
		return "", err
	}
	value = strings.Trim(value, "\t\n\r ")
	if strings.ContainsAny(value, "\x00\r\n") {
		return "", vmi.NewTypeError(fmt.Sprintf("Headers.%s: \"%s\" is an invalid header value.", method, value))
	}
	return value, nil
}

// isHTTPToken reports whether s is a token (RFC 9110, 5.6.2).
func isHTTPToken(s string) bool {
	for i := range len(s) {
		c := s[i]
		switch {
		case c >= 'a' && c <= 'z', c >= 'A' && c <= 'Z', c >= '0' && c <= '9':
		case strings.IndexByte("!#$%&'*+-.^_`|~", c) >= 0:
		default:
			return false
		}
	}
	return s != ""
}

// appendHeader checks and appends a pair given by a script.
func appendHeader(vmi *vm.VM, h *FetchHeaders, name, value vm.Value) error {
	n, err := headerName(vmi, "append", name)
	if err != nil {
		return err
	}
	v, err := headerValue(vmi, "append", value)
	if err != nil {
		return err
	}
	h.append(n, v)
	return nil
}

// headersFromInit is the header list a HeadersInit describes: another
// Headers, an iterable of pairs, or an object with a header per property. It
// can run script code, so it must be called on the VM's goroutine.
func headersFromInit(vmi *vm.VM, init vm.Value) (*FetchHeaders, error) {
	h := newFetchHeaders()
	if init.IsUndefined() {
		return h, nil
	}
	if src := headersOf(init); src != nil {
		return src.clone(), nil
	}
	if !isObjectValue(init) {
		return nil, vmi.NewTypeError("Headers constructor: Argument 1 could not be converted to one of: sequence<sequence<ByteString>>, record<ByteString, ByteString>.")
	}
	method, err := getIteratorMethod(vmi, init)
	if err != nil {
		return nil, err
	}
	if method.IsUndefined() {
		return h, appendHeaderRecord(vmi, h, init)
	}
	pairs, err := iterableToList(vmi, init, method)
	if err != nil {
		return nil, err
	}
	for i, pair := range pairs {
		method := vm.Undefined
		if isObjectValue(pair) {
			if method, err = getIteratorMethod(vmi, pair); err != nil {
				return nil, err
			}
		}
		if method.IsUndefined() {
			return nil, vmi.NewTypeError(fmt.Sprintf("Headers constructor: init[%d] (%s) is not iterable.", i, pair.Inspect()))
		}
		items, err := iterableToList(vmi, pair, method)
		if err != nil {
			return nil, err
		}
		if len(items) != 2 {
			return nil, vmi.NewTypeError(fmt.Sprintf("Headers constructor: expected name/value pair to be length 2, found %d.", len(items)))
		}
		if err := appendHeader(vmi, h, items[0], items[1]); err != nil {
			return nil, err
		}
	}
	return h, nil
}

// headersOfInit is the header list given as the headers member of a
// ResponseInit or RequestInit, or nil if it has none.
func headersOfInit(vmi *vm.VM, init vm.Value) (*FetchHeaders, error) {
	if !isObjectValue(init) {
		return nil, nil
	}
	headers, err := vmi.GetProperty(init, "headers")
	if err != nil || headers.IsUndefined() {
		return nil, err
	}
	return headersFromInit(vmi, headers)
}

func appendHeaderRecord(vmi *vm.VM, h *FetchHeaders, record vm.Value) error {
	keys, err := EnumerableOwnKeys(vmi, record)
	if err != nil {
		return err
	}
	for _, key := range keys {
		value, err := vmi.GetProperty(record, key)
		if err != nil {
			return err
		}
		if err := appendHeader(vmi, h, vm.NewString(key), value); err != nil {
			return err
		}
	}
	return nil
}

// headersOf returns the header list behind a Headers object, or nil.
func headersOf(v vm.Value) *FetchHeaders {
	if v.Type() != vm.TypeObject {
		return nil
	}
	h, _ := v.AsPlainObject().InternalSlots().(*FetchHeaders)
	return h
}

// createHeadersObject creates the Headers object for h.
func createHeadersObject(vmi *vm.VM, h *FetchHeaders) vm.Value {
	proto := vmi.CurrentRealm().HeadersPrototype
	if !proto.IsObject() {
		proto = vmi.ObjectPrototype
	}
	return headersObjectWithPrototype(h, proto)
}

func headersObjectWithPrototype(h *FetchHeaders, proto vm.Value) vm.Value {
	obj := vm.NewObject(proto)
	obj.AsPlainObject().SetInternalSlots(h)
	return obj
}

// headersIterator is the state of a Headers iterator. It looks at the list
// anew on each step, so it sees changes made on the way.
type headersIterator struct {
	headers *FetchHeaders
	index   int
	pick    func(header [2]string) vm.Value
}

// installHeaders defines the Headers global of the realm being set up.
func installHeaders(ctx *RuntimeContext) error {
	vmi := ctx.VM
	proto := vm.NewObject(vmi.ObjectPrototype).AsPlainObject()
	protoVal := vm.NewValueFromPlainObject(proto)
	vmi.CurrentRealm().HeadersPrototype = protoVal

	ctor := vm.NewConstructorWithProps(0, true, "Headers", func(args []vm.Value) (vm.Value, error) {
		newTarget := vmi.GetNewTarget()
		if newTarget.IsUndefined() {
			return vm.Undefined, vmi.NewTypeError("Class constructor Headers cannot be invoked without 'new'")
		}
		h := newFetchHeaders()
		if len(args) > 0 {
			var err error
			if h, err = headersFromInit(vmi, args[0]); err != nil {
				return vm.Undefined, err
			}
		}
		// OrdinaryCreateFromConstructor: a subclass's prototype, else ours.
		p, err := vmi.GetProperty(newTarget, "prototype")
		if err != nil {
			return vm.Undefined, err
		}
		if !p.IsObject() {
			p = protoVal
		}
		return headersObjectWithPrototype(h, p), nil
	})
	ctor.AsNativeFunctionWithProps().Properties.DefineFixedProperty("prototype", protoVal)
	proto.SetOwnNonEnumerable("constructor", ctor)

	yes, no := true, false
	// method defines a method that needs at least arity arguments.
	method := func(name string, arity int, fn func(h *FetchHeaders, args []vm.Value) (vm.Value, error)) vm.Value {
		f := vm.NewNativeFunction(arity, true, name, func(args []vm.Value) (vm.Value, error) {
			h := headersOf(vmi.GetThis())
			if h == nil {
				return vm.Undefined, vmi.NewTypeError("Illegal invocation")
			}
			if len(args) < arity {
				return vm.Undefined, vmi.NewTypeError(missingArguments("Headers."+name, arity, len(args)))
			}
			return fn(h, args)
		})
		proto.DefineOwnProperty(name, f, &yes, &yes, &yes)
		return f
	}
	mutable := func(h *FetchHeaders) error {
		if h.immutable {
			return vmi.NewTypeError("immutable")
		}
		return nil
	}

	method("append", 2, func(h *FetchHeaders, args []vm.Value) (vm.Value, error) {
		if err := mutable(h); err != nil {
			return vm.Undefined, err
		}
		return vm.Undefined, appendHeader(vmi, h, args[0], args[1])
	})
	method("delete", 1, func(h *FetchHeaders, args []vm.Value) (vm.Value, error) {
		name, err := headerName(vmi, "delete", args[0])
		if err == nil {
			err = mutable(h)
		}
		if err != nil {
			return vm.Undefined, err
		}
		h.delete(name)
		return vm.Undefined, nil
	})
	method("get", 1, func(h *FetchHeaders, args []vm.Value) (vm.Value, error) {
		name, err := headerName(vmi, "get", args[0])
		if err != nil {
			return vm.Undefined, err
		}
		if value, ok := h.get(name); ok {
			return vm.NewString(value), nil
		}
		return vm.Null, nil
	})
	method("has", 1, func(h *FetchHeaders, args []vm.Value) (vm.Value, error) {
		name, err := headerName(vmi, "has", args[0])
		if err != nil {
			return vm.Undefined, err
		}
		_, ok := h.get(name)
		return vm.BooleanValue(ok), nil
	})
	method("set", 2, func(h *FetchHeaders, args []vm.Value) (vm.Value, error) {
		name, err := headerName(vmi, "set", args[0])
		if err != nil {
			return vm.Undefined, err
		}
		value, err := headerValue(vmi, "set", args[1])
		if err == nil {
			err = mutable(h)
		}
		if err != nil {
			return vm.Undefined, err
		}
		h.set(name, value)
		return vm.Undefined, nil
	})
	method("getSetCookie", 0, func(h *FetchHeaders, _ []vm.Value) (vm.Value, error) {
		var cookies []vm.Value
		for _, value := range h.headers.Values("Set-Cookie") {
			cookies = append(cookies, vm.NewString(value))
		}
		return vm.NewArrayWithArgs(cookies), nil
	})

	iterProto := vm.NewObject(vmi.IteratorPrototype)
	iterProto.AsPlainObject().SetOwn("next", vm.NewNativeFunction(0, false, "next", func([]vm.Value) (vm.Value, error) {
		var it *headersIterator
		if this := vmi.GetThis(); this.Type() == vm.TypeObject {
			it, _ = this.AsPlainObject().InternalSlots().(*headersIterator)
		}
		if it == nil {
			return vm.Undefined, vmi.NewTypeError("'next' called on an object that does not implement interface Headers Iterator.")
		}
		list := it.headers.sortAndCombine()
		if it.index >= len(list) {
			return createIterResultObject(vmi, vm.Undefined, true), nil
		}
		it.index++
		return createIterResultObject(vmi, it.pick(list[it.index-1]), false), nil
	}))
	tag := func(obj *vm.PlainObject, name string) {
		obj.DefineOwnPropertyByKey(vm.NewSymbolKey(SymbolToStringTag), vm.NewString(name), &no, &no, &yes)
	}
	tag(iterProto.AsPlainObject(), "Headers Iterator")
	tag(proto, "Headers")

	iterator := func(name string, pick func(header [2]string) vm.Value) vm.Value {
		return method(name, 0, func(h *FetchHeaders, _ []vm.Value) (vm.Value, error) {
			it := vm.NewObject(iterProto)
			it.AsPlainObject().SetInternalSlots(&headersIterator{headers: h, pick: pick})
			return it, nil
		})
	}
	iterator("keys", func(header [2]string) vm.Value { return vm.NewString(header[0]) })
	iterator("values", func(header [2]string) vm.Value { return vm.NewString(header[1]) })
	entries := iterator("entries", func(header [2]string) vm.Value {
		return vm.NewArrayWithArgs([]vm.Value{vm.NewString(header[0]), vm.NewString(header[1])})
	})
	proto.DefineOwnPropertyByKey(vm.NewSymbolKey(SymbolIterator), entries, &yes, &no, &yes)

	method("forEach", 1, func(h *FetchHeaders, args []vm.Value) (vm.Value, error) {
		this := vmi.GetThis()
		if !args[0].IsCallable() {
			return vm.Undefined, vmi.NewTypeError("Failed to execute 'forEach' on 'Headers': parameter 1 is not of type 'Function'.")
		}
		thisArg := vm.Undefined
		if len(args) > 1 {
			thisArg = args[1]
		}
		for i := 0; i < len(h.sortAndCombine()); i++ {
			header := h.sortAndCombine()[i]
			if _, err := vmi.Call(args[0], thisArg, []vm.Value{vm.NewString(header[1]), vm.NewString(header[0]), this}); err != nil {
				return vm.Undefined, err
			}
		}
		return vm.Undefined, nil
	})

	return ctx.DefineGlobal("Headers", ctor)
}

// missingArguments is the message of the TypeError for a call with too few
// arguments.
func missingArguments(function string, want, got int) string {
	plural, only := "s", ""
	if want == 1 {
		plural = ""
	}
	if got > 0 {
		only = "only "
	}
	return fmt.Sprintf("%s: %d argument%s required, but %s%d found.", function, want, plural, only, got)
}

// headersTypes returns the types Headers and HeadersInit.
func headersTypes() (headers, init types.Type) {
	str := types.String
	pair := &types.TupleType{ElementTypes: []types.Type{str, str}}
	iterator := func(of types.Type) types.Type {
		return types.NewSimpleFunction(nil, types.NewInstantiatedType(types.IterableIteratorGeneric, []types.Type{of}))
	}
	h := types.NewObjectType()
	callback := types.NewSimpleFunction([]types.Type{str, str, h}, types.Void)
	h.WithProperty("append", types.NewSimpleFunction([]types.Type{str, str}, types.Void)).
		WithProperty("delete", types.NewSimpleFunction([]types.Type{str}, types.Void)).
		WithProperty("get", types.NewSimpleFunction([]types.Type{str}, types.NewUnionType(str, types.Null))).
		WithProperty("getSetCookie", types.NewSimpleFunction(nil, &types.ArrayType{ElementType: str})).
		WithProperty("has", types.NewSimpleFunction([]types.Type{str}, types.Boolean)).
		WithProperty("set", types.NewSimpleFunction([]types.Type{str, str}, types.Void)).
		WithProperty("forEach", types.NewOptionalFunction([]types.Type{callback, types.Any}, types.Void, []bool{false, true})).
		WithProperty("entries", iterator(pair)).
		WithProperty("keys", iterator(str)).
		WithProperty("values", iterator(str)).
		WithProperty("__COMPUTED_PROPERTY__", iterator(pair)) // [Symbol.iterator]()

	record := types.NewObjectType()
	record.IndexSignatures = []*types.IndexSignature{{KeyType: str, ValueType: str}}
	return h, types.NewUnionType(&types.ArrayType{ElementType: pair}, record, h)
}
