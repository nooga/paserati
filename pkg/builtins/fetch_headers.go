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
	err := eachPair(vmi, init, func(name, value vm.Value) error {
		return appendHeader(vmi, h, name, value)
	}, func(i int, pair vm.Value, length int) error {
		if length < 0 {
			return vmi.NewTypeError(fmt.Sprintf("Headers constructor: init[%d] (%s) is not iterable.", i, pair.Inspect()))
		}
		return vmi.NewTypeError(fmt.Sprintf("Headers constructor: expected name/value pair to be length 2, found %d.", length))
	})
	if err != nil {
		return nil, err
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

// eachPair calls add with each pair of init, which is an iterable of pairs or
// an object with a pair per property. bad makes the error for the i-th item of
// the iterable if that is not a pair; length is -1 if it is not iterable.
func eachPair(vmi *vm.VM, init vm.Value, add func(name, value vm.Value) error, bad func(i int, item vm.Value, length int) error) error {
	method, err := getIteratorMethod(vmi, init)
	if err != nil {
		return err
	}
	if method.IsUndefined() {
		keys, err := EnumerableOwnKeys(vmi, init)
		if err != nil {
			return err
		}
		for _, key := range keys {
			value, err := vmi.GetProperty(init, key)
			if err != nil {
				return err
			}
			if err := add(vm.NewString(key), value); err != nil {
				return err
			}
		}
		return nil
	}
	pairs, err := iterableToList(vmi, init, method)
	if err != nil {
		return err
	}
	for i, pair := range pairs {
		method := vm.Undefined
		if isObjectValue(pair) {
			if method, err = getIteratorMethod(vmi, pair); err != nil {
				return err
			}
		}
		if method.IsUndefined() {
			return bad(i, pair, -1)
		}
		items, err := iterableToList(vmi, pair, method)
		if err != nil {
			return err
		}
		if len(items) != 2 {
			return bad(i, pair, len(items))
		}
		if err := add(items[0], items[1]); err != nil {
			return err
		}
	}
	return nil
}

// headersOf returns the header list behind a Headers object, or nil.
func headersOf(v vm.Value) *FetchHeaders {
	h, _ := webState[*FetchHeaders](v)
	return h
}

func (h *FetchHeaders) pairCount() int { return len(h.sortAndCombine()) }

func (h *FetchHeaders) pairAt(i int) (name, value vm.Value) {
	header := h.sortAndCombine()[i]
	return vm.NewString(header[0]), vm.NewString(header[1])
}

// installHeaders defines the Headers global of the realm being set up.
func installHeaders(ctx *RuntimeContext) (*webClass[*FetchHeaders], error) {
	vmi := ctx.VM
	c := newWebClass(vmi, "Headers", 0, func(args []vm.Value) (*FetchHeaders, error) {
		if len(args) == 0 {
			return newFetchHeaders(), nil
		}
		return headersFromInit(vmi, args[0])
	})
	mutable := func(h *FetchHeaders) error {
		if h.immutable {
			return vmi.NewTypeError("immutable")
		}
		return nil
	}

	c.method("append", 2, func(h *FetchHeaders, args []vm.Value) (vm.Value, error) {
		if err := mutable(h); err != nil {
			return vm.Undefined, err
		}
		return vm.Undefined, appendHeader(vmi, h, args[0], args[1])
	})
	c.method("delete", 1, func(h *FetchHeaders, args []vm.Value) (vm.Value, error) {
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
	c.method("get", 1, func(h *FetchHeaders, args []vm.Value) (vm.Value, error) {
		name, err := headerName(vmi, "get", args[0])
		if err != nil {
			return vm.Undefined, err
		}
		if value, ok := h.get(name); ok {
			return vm.NewString(value), nil
		}
		return vm.Null, nil
	})
	c.method("has", 1, func(h *FetchHeaders, args []vm.Value) (vm.Value, error) {
		name, err := headerName(vmi, "has", args[0])
		if err != nil {
			return vm.Undefined, err
		}
		_, ok := h.get(name)
		return vm.BooleanValue(ok), nil
	})
	c.method("set", 2, func(h *FetchHeaders, args []vm.Value) (vm.Value, error) {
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
	c.method("getSetCookie", 0, func(h *FetchHeaders, _ []vm.Value) (vm.Value, error) {
		var cookies []vm.Value
		for _, value := range h.headers.Values("Set-Cookie") {
			cookies = append(cookies, vm.NewString(value))
		}
		return vm.NewArrayWithArgs(cookies), nil
	})

	c.iterable(func(h *FetchHeaders) pairList { return h })
	return c, ctx.DefineGlobal("Headers", c.ctor)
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
func headersTypes(iterator *types.GenericType) (headers, init types.Type) {
	str := types.String
	pair := &types.TupleType{ElementTypes: []types.Type{str, str}}
	h := types.NewObjectType()
	h.WithProperty("append", types.NewSimpleFunction([]types.Type{str, str}, types.Void)).
		WithProperty("delete", types.NewSimpleFunction([]types.Type{str}, types.Void)).
		WithProperty("get", types.NewSimpleFunction([]types.Type{str}, types.NewUnionType(str, types.Null))).
		WithProperty("getSetCookie", types.NewSimpleFunction(nil, &types.ArrayType{ElementType: str})).
		WithProperty("has", types.NewSimpleFunction([]types.Type{str}, types.Boolean)).
		WithProperty("set", types.NewSimpleFunction([]types.Type{str, str}, types.Void))
	withPairMembers(h, str, iterator)

	record := types.NewObjectType()
	record.IndexSignatures = []*types.IndexSignature{{KeyType: str, ValueType: str}}
	return h, types.NewUnionType(&types.ArrayType{ElementType: pair}, record, h)
}
