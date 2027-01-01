package builtins

import (
	"net/url"
	"slices"
	"strconv"
	"strings"

	"github.com/nooga/paserati/pkg/types"
	"github.com/nooga/paserati/pkg/vm"
)

// URLInitializer provides the WHATWG URL and URLSearchParams classes (#624),
// built on net/url with the WHATWG rules that matter most in practice for
// the special schemes (http, https, ws, wss, ftp, file): lower-cased host,
// default port dropped, "/" for an empty path, backslash as slash.
type URLInitializer struct{}

func (u *URLInitializer) Name() string  { return "URL" }
func (u *URLInitializer) Priority() int { return 430 }

var specialSchemePorts = map[string]string{
	"http": "80", "https": "443", "ws": "80", "wss": "443", "ftp": "21", "file": "",
}

// urlTypes are the instance types of URLSearchParams, whose entries iterator
// iterates, and URL.
func urlTypes(iterator *types.GenericType) (params, inst *types.ObjectType) {
	optStr := func(params ...types.Type) *types.ObjectType {
		opt := make([]bool, len(params))
		for i := range opt {
			opt[i] = i > 0
		}
		return types.NewFunctionType(&types.Signature{ParameterTypes: params, ReturnType: types.Void, OptionalParams: opt})
	}
	params = types.NewObjectType().
		WithProperty("size", types.Number).
		WithProperty("append", types.NewSimpleFunction([]types.Type{types.String, types.String}, types.Void)).
		WithProperty("delete", optStr(types.String, types.String)).
		WithProperty("get", types.NewSimpleFunction([]types.Type{types.String}, types.NewUnionType(types.String, types.Null))).
		WithProperty("getAll", types.NewSimpleFunction([]types.Type{types.String}, &types.ArrayType{ElementType: types.String})).
		WithProperty("has", types.NewFunctionType(&types.Signature{ParameterTypes: []types.Type{types.String, types.String}, ReturnType: types.Boolean, OptionalParams: []bool{false, true}})).
		WithProperty("set", types.NewSimpleFunction([]types.Type{types.String, types.String}, types.Void)).
		WithProperty("sort", types.NewSimpleFunction(nil, types.Void)).
		WithProperty("toString", types.NewSimpleFunction(nil, types.String))
	withPairMembers(params, types.String, iterator)
	inst = types.NewObjectType()
	for _, p := range []string{"href", "origin", "protocol", "username", "password", "host", "hostname", "port", "pathname", "search", "hash"} {
		inst = inst.WithProperty(p, types.String)
	}
	inst = inst.WithProperty("searchParams", params).
		WithProperty("toString", types.NewSimpleFunction(nil, types.String)).
		WithProperty("toJSON", types.NewSimpleFunction(nil, types.String))
	return params, inst
}

func (u *URLInitializer) InitTypes(ctx *TypeContext) error {
	params, inst := urlTypes(ctx.iterators().URLSearchParams)
	paramsCtor := types.NewObjectType().
		WithSimpleConstructSignature([]types.Type{}, params).
		WithSimpleConstructSignature([]types.Type{types.Any}, params).
		WithProperty("prototype", params)
	if err := ctx.DefineGlobal("URLSearchParams", paramsCtor); err != nil {
		return err
	}

	strOrURL := types.NewUnionType(types.String, inst)
	ctor := types.NewObjectType().
		WithSimpleConstructSignature([]types.Type{strOrURL}, inst).
		WithSimpleConstructSignature([]types.Type{strOrURL, strOrURL}, inst).
		WithProperty("prototype", inst).
		WithProperty("canParse", types.NewFunctionType(&types.Signature{ParameterTypes: []types.Type{strOrURL, strOrURL}, ReturnType: types.Boolean, OptionalParams: []bool{false, true}})).
		WithProperty("parse", types.NewFunctionType(&types.Signature{ParameterTypes: []types.Type{strOrURL, strOrURL}, ReturnType: types.NewUnionType(inst, types.Null), OptionalParams: []bool{false, true}}))
	return ctx.DefineGlobal("URL", ctor)
}

// parseWebURL parses input (against base when given) into a normalized
// absolute URL.
func parseWebURL(input string, base *string) (*url.URL, bool) {
	clean := func(s string) string {
		return strings.TrimFunc(s, func(r rune) bool { return r <= ' ' })
	}
	input = clean(input)
	var u *url.URL
	if base != nil {
		b, ok := parseWebURL(*base, nil)
		if !ok {
			return nil, false
		}
		if isSpecialScheme(b.Scheme) {
			input = strings.ReplaceAll(input, "\\", "/")
		}
		ref, err := url.Parse(input)
		if err != nil {
			return nil, false
		}
		if ref.Scheme != "" {
			return parseWebURL(input, nil)
		}
		u = b.ResolveReference(ref)
	} else {
		if i := strings.Index(input, ":"); i > 0 && isSpecialScheme(strings.ToLower(input[:i])) {
			input = strings.ReplaceAll(input, "\\", "/")
		}
		parsed, err := url.Parse(input)
		if err != nil || parsed.Scheme == "" {
			return nil, false
		}
		u = parsed
	}
	return normalizeWebURL(u)
}

// removeDotSegments resolves "." and ".." path segments (RFC 3986 5.2.4),
// keeping a trailing slash.
func removeDotSegments(p string) string {
	segs := strings.Split(p, "/")
	out := make([]string, 0, len(segs))
	for i, seg := range segs {
		last := i == len(segs)-1
		switch seg {
		case ".", "%2e", "%2E":
			if last {
				out = append(out, "")
			}
		case "..", ".%2e", "%2e.", "%2e%2e", ".%2E", "%2E.", "%2E%2E":
			if len(out) > 1 {
				out = out[:len(out)-1]
			}
			if last {
				out = append(out, "")
			}
		default:
			out = append(out, seg)
		}
	}
	res := strings.Join(out, "/")
	if !strings.HasPrefix(res, "/") {
		res = "/" + res
	}
	return res
}

// encodeQuerySet percent-encodes the bytes of a raw query that the WHATWG
// query percent-encode set covers (controls, space, ", #, <, >, and ' for
// special schemes); existing escapes are kept.
func encodeQuerySet(q string, special bool) string {
	const hex = "0123456789ABCDEF"
	var b strings.Builder
	for i := 0; i < len(q); i++ {
		c := q[i]
		if c <= ' ' || c == '"' || c == '#' || c == '<' || c == '>' || c == 0x7F || (special && c == '\'') {
			b.WriteByte('%')
			b.WriteByte(hex[c>>4])
			b.WriteByte(hex[c&15])
			continue
		}
		b.WriteByte(c)
	}
	return b.String()
}

func isSpecialScheme(s string) bool {
	_, ok := specialSchemePorts[s]
	return ok
}

func normalizeWebURL(u *url.URL) (*url.URL, bool) {
	u.Scheme = strings.ToLower(u.Scheme)
	u.RawQuery = encodeQuerySet(u.RawQuery, isSpecialScheme(u.Scheme))
	if u.Opaque == "" && strings.HasPrefix(u.Path, "/") {
		u.Path = removeDotSegments(u.Path)
		u.RawPath = ""
	}
	if !isSpecialScheme(u.Scheme) {
		return u, true
	}
	if u.Opaque != "" {
		// "http:example.com" - a special URL always has an authority.
		rest := strings.TrimLeft(u.Opaque, "/")
		reparsed, err := url.Parse(u.Scheme + "://" + rest)
		if err != nil {
			return nil, false
		}
		u = reparsed
	}
	u.Host = strings.ToLower(u.Host)
	if u.Host == "" && u.Scheme != "file" {
		return nil, false
	}
	if port := u.Port(); port != "" {
		n, err := strconv.Atoi(port)
		if err != nil || n > 65535 {
			return nil, false
		}
		if strconv.Itoa(n) == specialSchemePorts[u.Scheme] {
			u.Host = strings.TrimSuffix(u.Host, ":"+port)
		} else if strconv.Itoa(n) != port {
			u.Host = strings.TrimSuffix(u.Host, ":"+port) + ":" + strconv.Itoa(n)
		}
	}
	if u.Path == "" {
		u.Path = "/"
		u.RawPath = ""
	}
	return u, true
}

func (u *URLInitializer) InitRuntime(ctx *RuntimeContext) error {
	vmInstance := ctx.VM

	urlProto := vm.NewObject(vmInstance.ObjectPrototype).AsPlainObject()

	params := newSearchParamsClass(vmInstance)
	if err := ctx.DefineGlobal("URLSearchParams", params.ctor); err != nil {
		return err
	}

	toStringArg := func(v vm.Value) string {
		if v.IsObject() {
			if href, ok := v.AsPlainObject().GetInternal("[[URLHref]]"); ok {
				return href.ToString()
			}
		}
		return v.ToString()
	}
	parseArgs := func(args []vm.Value) (*url.URL, bool) {
		input := ""
		if len(args) > 0 {
			input = toStringArg(args[0])
		}
		var base *string
		if len(args) > 1 && args[1].Type() != vm.TypeUndefined {
			b := toStringArg(args[1])
			base = &b
		}
		return parseWebURL(input, base)
	}

	urlCtor := makeConstructor(vmInstance, "URL", urlProto, func(args []vm.Value) (vm.Value, error) {
		u, ok := parseArgs(args)
		if !ok {
			input := ""
			if len(args) > 0 {
				input = toStringArg(args[0])
			}
			return vm.Undefined, vmInstance.NewTypeError("Invalid URL: " + input)
		}
		return newURLObject(vmInstance, u, urlProto, params), nil
	})
	props := urlCtor.AsNativeFunctionWithProps().Properties
	props.SetOwnNonEnumerable("canParse", vm.NewNativeFunction(1, false, "canParse", func(args []vm.Value) (vm.Value, error) {
		_, ok := parseArgs(args)
		return vm.BooleanValue(ok), nil
	}))
	props.SetOwnNonEnumerable("parse", vm.NewNativeFunction(1, false, "parse", func(args []vm.Value) (vm.Value, error) {
		u, ok := parseArgs(args)
		if !ok {
			return vm.Null, nil
		}
		return newURLObject(vmInstance, u, urlProto, params), nil
	}))
	return ctx.DefineGlobal("URL", urlCtor)
}

// makeConstructor wraps fn as a constructor whose prototype is proto.
func makeConstructor(vmInstance *vm.VM, name string, proto *vm.PlainObject, fn func(args []vm.Value) (vm.Value, error)) vm.Value {
	ctor := vm.NewConstructorWithProps(0, true, name, fn)
	ctor.AsNativeFunctionWithProps().Properties.DefineFixedProperty("prototype", vm.NewValueFromPlainObject(proto))
	proto.SetOwnNonEnumerable("constructor", ctor)
	return ctor
}

// webURLHref serializes u the way URL.href does.
func webURLHref(u *url.URL) string {
	return u.String()
}

func newURLObject(vmInstance *vm.VM, u *url.URL, proto *vm.PlainObject, params *webClass[*searchParams]) vm.Value {
	objVal := vm.NewObject(vm.NewValueFromPlainObject(proto))
	obj := objVal.AsPlainObject()
	sp := &searchParams{}
	sp.parse(u.RawQuery)
	sync := func() {
		obj.SetInternal("[[URLHref]]", vm.NewString(webURLHref(u)))
	}
	sp.onChange = func() {
		u.RawQuery = sp.serialize()
		u.ForceQuery = false
		sync()
	}
	sync()
	paramsVal := params.object(sp)

	f, t := false, true
	accessor := func(name string, get func() string, set func(string) error) {
		getter := vm.NewNativeFunction(0, false, "get "+name, func(args []vm.Value) (vm.Value, error) {
			return vm.NewString(get()), nil
		})
		setter := vm.Undefined
		if set != nil {
			setter = vm.NewNativeFunction(1, false, "set "+name, func(args []vm.Value) (vm.Value, error) {
				v := ""
				if len(args) > 0 {
					v = args[0].ToString()
				}
				if err := set(v); err != nil {
					return vm.Undefined, err
				}
				sync()
				return vm.Undefined, nil
			})
		}
		obj.DefineAccessorProperty(name, getter, true, setter, set != nil, &f, &t)
	}
	// reparse applies a component change by re-parsing the serialized URL,
	// keeping the old URL if the result is invalid (setters never throw,
	// except href).
	reparse := func(mutate func(c *url.URL)) {
		c := *u
		mutate(&c)
		if nu, ok := parseWebURL(c.String(), nil); ok {
			*u = *nu
			sp.parse(u.RawQuery)
		}
	}

	accessor("href", func() string { return webURLHref(u) }, func(v string) error {
		nu, ok := parseWebURL(v, nil)
		if !ok {
			return vmInstance.NewTypeError("Invalid URL: " + v)
		}
		*u = *nu
		sp.parse(u.RawQuery)
		return nil
	})
	accessor("origin", func() string {
		if isSpecialScheme(u.Scheme) && u.Scheme != "file" {
			return u.Scheme + "://" + u.Host
		}
		return "null"
	}, nil)
	accessor("protocol", func() string { return u.Scheme + ":" }, func(v string) error {
		scheme := strings.ToLower(strings.TrimSuffix(strings.SplitN(v, ":", 2)[0], ":"))
		if scheme != "" && isSpecialScheme(scheme) == isSpecialScheme(u.Scheme) {
			reparse(func(c *url.URL) { c.Scheme = scheme })
		}
		return nil
	})
	accessor("username", func() string {
		if u.User == nil {
			return ""
		}
		return u.User.Username()
	}, func(v string) error {
		reparse(func(c *url.URL) {
			pw, has := "", false
			if c.User != nil {
				pw, has = c.User.Password()
			}
			if has {
				c.User = url.UserPassword(v, pw)
			} else if v != "" {
				c.User = url.User(v)
			} else {
				c.User = nil
			}
		})
		return nil
	})
	accessor("password", func() string {
		if u.User == nil {
			return ""
		}
		pw, _ := u.User.Password()
		return pw
	}, func(v string) error {
		reparse(func(c *url.URL) {
			name := ""
			if c.User != nil {
				name = c.User.Username()
			}
			if v == "" && name == "" {
				c.User = nil
			} else if v == "" {
				c.User = url.User(name)
			} else {
				c.User = url.UserPassword(name, v)
			}
		})
		return nil
	})
	accessor("host", func() string { return u.Host }, func(v string) error {
		reparse(func(c *url.URL) { c.Host = v })
		return nil
	})
	accessor("hostname", func() string {
		h := u.Host
		if port := u.Port(); port != "" {
			h = strings.TrimSuffix(h, ":"+port)
		}
		return h
	}, func(v string) error {
		reparse(func(c *url.URL) {
			if port := c.Port(); port != "" {
				c.Host = v + ":" + port
			} else {
				c.Host = v
			}
		})
		return nil
	})
	accessor("port", func() string { return u.Port() }, func(v string) error {
		digits := v
		for i, r := range v {
			if r < '0' || r > '9' {
				digits = v[:i]
				break
			}
		}
		reparse(func(c *url.URL) {
			host := c.Host
			if port := c.Port(); port != "" {
				host = strings.TrimSuffix(host, ":"+port)
			}
			if digits != "" {
				host += ":" + digits
			}
			c.Host = host
		})
		return nil
	})
	accessor("pathname", func() string {
		if u.Opaque != "" {
			return u.Opaque
		}
		return u.EscapedPath()
	}, func(v string) error {
		if u.Opaque != "" {
			return nil
		}
		reparse(func(c *url.URL) {
			if !strings.HasPrefix(v, "/") {
				v = "/" + v
			}
			c.Path, c.RawPath = v, ""
		})
		return nil
	})
	accessor("search", func() string {
		if u.RawQuery == "" {
			return ""
		}
		return "?" + u.RawQuery
	}, func(v string) error {
		u.RawQuery = strings.TrimPrefix(v, "?")
		u.ForceQuery = false
		sp.parse(u.RawQuery)
		return nil
	})
	accessor("hash", func() string {
		if u.Fragment == "" {
			return ""
		}
		return "#" + u.EscapedFragment()
	}, func(v string) error {
		v = strings.TrimPrefix(v, "#")
		u.Fragment, u.RawFragment = v, ""
		if f, err := url.PathUnescape(v); err == nil {
			u.Fragment = f
		}
		return nil
	})
	obj.DefineAccessorProperty("searchParams", vm.NewNativeFunction(0, false, "get searchParams", func(args []vm.Value) (vm.Value, error) {
		return paramsVal, nil
	}), true, vm.Undefined, false, &f, &t)
	hrefFn := func(args []vm.Value) (vm.Value, error) { return vm.NewString(webURLHref(u)), nil }
	obj.SetOwnNonEnumerable("toString", vm.NewNativeFunction(0, false, "toString", hrefFn))
	obj.SetOwnNonEnumerable("toJSON", vm.NewNativeFunction(0, false, "toJSON", hrefFn))
	return objVal
}

// searchParams is a URLSearchParams list; onChange (set for a URL's
// searchParams) runs after every mutation to update the URL's query.
type searchParams struct {
	pairs    [][2]string
	onChange func()
}

func (sp *searchParams) changed() {
	if sp.onChange != nil {
		sp.onChange()
	}
}

// parse replaces the list with that of a query, which may start with "?".
func (sp *searchParams) parse(query string) { sp.parseForm(strings.TrimPrefix(query, "?")) }

// parseForm replaces the list with an application/x-www-form-urlencoded string.
func (sp *searchParams) parseForm(form string) {
	sp.pairs = sp.pairs[:0]
	for _, part := range strings.Split(form, "&") {
		if part == "" {
			continue
		}
		name, value, _ := strings.Cut(part, "=")
		sp.pairs = append(sp.pairs, [2]string{formDecode(name), formDecode(value)})
	}
}

func formDecode(s string) string {
	s = strings.ReplaceAll(s, "+", " ")
	var b strings.Builder
	for i := 0; i < len(s); i++ {
		if s[i] == '%' && i+2 < len(s) && isHex(s[i+1]) && isHex(s[i+2]) {
			n, _ := strconv.ParseUint(s[i+1:i+3], 16, 8)
			b.WriteByte(byte(n))
			i += 2
			continue
		}
		b.WriteByte(s[i])
	}
	return b.String()
}

func isHex(c byte) bool {
	return c >= '0' && c <= '9' || c >= 'a' && c <= 'f' || c >= 'A' && c <= 'F'
}

// formEncode is the application/x-www-form-urlencoded byte serializer.
func formEncode(s string) string {
	const hex = "0123456789ABCDEF"
	var b strings.Builder
	for _, c := range []byte(vm.UTF16ToString(vm.StringToUTF16(s))) {
		switch {
		case c == ' ':
			b.WriteByte('+')
		case c >= 'a' && c <= 'z', c >= 'A' && c <= 'Z', c >= '0' && c <= '9', c == '*', c == '-', c == '.', c == '_':
			b.WriteByte(c)
		default:
			b.WriteByte('%')
			b.WriteByte(hex[c>>4])
			b.WriteByte(hex[c&15])
		}
	}
	return b.String()
}

func (sp *searchParams) serialize() string {
	parts := make([]string, len(sp.pairs))
	for i, p := range sp.pairs {
		parts[i] = formEncode(p[0]) + "=" + formEncode(p[1])
	}
	return strings.Join(parts, "&")
}

// init fills a new list from the constructor argument: a string, another
// URLSearchParams, an iterable of pairs, or a record.
func (sp *searchParams) init(vmi *vm.VM, init vm.Value) error {
	if init.IsUndefined() || init.Type() == vm.TypeNull {
		return nil
	}
	if src, ok := webState[*searchParams](init); ok {
		sp.pairs = append(sp.pairs, src.pairs...)
		return nil
	}
	if !isObjectValue(init) {
		query, err := toUSVString(vmi, init)
		if err == nil {
			sp.parse(query)
		}
		return err
	}
	return eachPair(vmi, init, func(name, value vm.Value) error {
		n, err := toUSVString(vmi, name)
		if err != nil {
			return err
		}
		v, err := toUSVString(vmi, value)
		if err == nil {
			sp.pairs = append(sp.pairs, [2]string{n, v})
		}
		return err
	}, func(int, vm.Value, int) error {
		return vmi.NewTypeError("Each query pair must be an iterable [name, value] tuple")
	})
}

func (sp *searchParams) pairCount() int { return len(sp.pairs) }

func (sp *searchParams) pairAt(i int) (name, value vm.Value) {
	return vm.NewString(sp.pairs[i][0]), vm.NewString(sp.pairs[i][1])
}

// newSearchParamsClass creates the URLSearchParams class.
func newSearchParamsClass(vmi *vm.VM) *webClass[*searchParams] {
	c := newWebClass(vmi, "URLSearchParams", 0, func(args []vm.Value) (*searchParams, error) {
		sp := &searchParams{}
		if len(args) == 0 {
			return sp, nil
		}
		return sp, sp.init(vmi, args[0])
	})
	// method defines a method that takes strings: at least required and at
	// most max of them, of which the others may be undefined.
	method := func(name string, required, max int, fn func(sp *searchParams, args []string) vm.Value) {
		c.method(name, required, func(sp *searchParams, args []vm.Value) (vm.Value, error) {
			var strs []string
			for i := 0; i < len(args) && i < max; i++ {
				if i >= required && args[i].IsUndefined() {
					break
				}
				s, err := toUSVString(vmi, args[i])
				if err != nil {
					return vm.Undefined, err
				}
				strs = append(strs, s)
			}
			return fn(sp, strs), nil
		})
	}
	matches := func(p [2]string, args []string) bool {
		return p[0] == args[0] && (len(args) < 2 || p[1] == args[1])
	}

	c.getter("size", func(sp *searchParams) vm.Value { return vm.NumberValue(float64(len(sp.pairs))) })
	method("append", 2, 2, func(sp *searchParams, args []string) vm.Value {
		sp.pairs = append(sp.pairs, [2]string{args[0], args[1]})
		sp.changed()
		return vm.Undefined
	})
	method("delete", 1, 2, func(sp *searchParams, args []string) vm.Value {
		sp.pairs = slices.DeleteFunc(sp.pairs, func(p [2]string) bool { return matches(p, args) })
		sp.changed()
		return vm.Undefined
	})
	method("get", 1, 1, func(sp *searchParams, args []string) vm.Value {
		for _, p := range sp.pairs {
			if p[0] == args[0] {
				return vm.NewString(p[1])
			}
		}
		return vm.Null
	})
	method("getAll", 1, 1, func(sp *searchParams, args []string) vm.Value {
		var out []vm.Value
		for _, p := range sp.pairs {
			if p[0] == args[0] {
				out = append(out, vm.NewString(p[1]))
			}
		}
		return vm.NewArrayWithArgs(out)
	})
	method("has", 1, 2, func(sp *searchParams, args []string) vm.Value {
		return vm.BooleanValue(slices.ContainsFunc(sp.pairs, func(p [2]string) bool { return matches(p, args) }))
	})
	method("set", 2, 2, func(sp *searchParams, args []string) vm.Value {
		out := sp.pairs[:0]
		found := false
		for _, p := range sp.pairs {
			if p[0] == args[0] {
				if found {
					continue
				}
				found = true
				p[1] = args[1]
			}
			out = append(out, p)
		}
		sp.pairs = out
		if !found {
			sp.pairs = append(sp.pairs, [2]string{args[0], args[1]})
		}
		sp.changed()
		return vm.Undefined
	})
	method("sort", 0, 0, func(sp *searchParams, _ []string) vm.Value {
		// Stable, by UTF-16 code units of the name.
		slices.SortStableFunc(sp.pairs, func(a, b [2]string) int {
			return slices.Compare(vm.StringToUTF16(a[0]), vm.StringToUTF16(b[0]))
		})
		sp.changed()
		return vm.Undefined
	})
	method("toString", 0, 0, func(sp *searchParams, _ []string) vm.Value { return vm.NewString(sp.serialize()) })
	c.iterable(func(sp *searchParams) pairList { return sp })
	return c
}
