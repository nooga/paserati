package builtins

import (
	"strings"

	"github.com/nooga/paserati/pkg/types"
	"github.com/nooga/paserati/pkg/vm"
)

// Annex B (Additional ECMAScript Features for Web Browsers) built-ins:
// the String.prototype HTML methods (B.2.2.2 - B.2.2.14) and the global
// escape / unescape functions (B.2.1).

// annexBHTMLMethods lists name, tag and attribute for each CreateHTML user.
var annexBHTMLMethods = []struct{ name, tag, attr string }{
	{"anchor", "a", "name"},
	{"big", "big", ""},
	{"blink", "blink", ""},
	{"bold", "b", ""},
	{"fixed", "tt", ""},
	{"fontcolor", "font", "color"},
	{"fontsize", "font", "size"},
	{"italics", "i", ""},
	{"link", "a", "href"},
	{"small", "small", ""},
	{"strike", "strike", ""},
	{"sub", "sub", ""},
	{"sup", "sup", ""},
}

// annexBStringProtoTypes adds the HTML method signatures to String.prototype's type.
func annexBStringProtoTypes(t *types.ObjectType) *types.ObjectType {
	for _, m := range annexBHTMLMethods {
		if m.attr != "" {
			t = t.WithProperty(m.name, types.NewSimpleFunction([]types.Type{types.Any}, types.String))
		} else {
			t = t.WithProperty(m.name, types.NewSimpleFunction([]types.Type{}, types.String))
		}
	}
	return t
}

// installAnnexBStringHTML defines the HTML methods on String.prototype.
func installAnnexBStringHTML(vmInstance *vm.VM, stringProto *vm.PlainObject) {
	for _, m := range annexBHTMLMethods {
		m := m
		arity := 0
		if m.attr != "" {
			arity = 1
		}
		fn := vm.NewNativeFunction(arity, false, m.name, func(args []vm.Value) (vm.Value, error) {
			// CreateHTML(string, tag, attribute, value)
			thisVal := vmInstance.GetThis()
			if err := requireObjectCoercible(vmInstance, thisVal, m.name); err != nil {
				return vm.Undefined, err
			}
			s, err := getStringValueWithVM(vmInstance, thisVal)
			if err != nil {
				return vm.Undefined, err
			}
			var b strings.Builder
			b.WriteString("<")
			b.WriteString(m.tag)
			if m.attr != "" {
				v := vm.Undefined
				if len(args) > 0 {
					v = args[0]
				}
				vs, err := getStringValueWithVM(vmInstance, v)
				if err != nil {
					return vm.Undefined, err
				}
				b.WriteString(" ")
				b.WriteString(m.attr)
				b.WriteString("=\"")
				b.WriteString(strings.ReplaceAll(vs, "\"", "&quot;"))
				b.WriteString("\"")
			}
			b.WriteString(">")
			b.WriteString(s)
			b.WriteString("</")
			b.WriteString(m.tag)
			b.WriteString(">")
			return vm.NewString(b.String()), nil
		})
		stringProto.SetOwnNonEnumerable(m.name, fn)
	}
}

const annexBHex = "0123456789ABCDEF"

func annexBEscapeUnescaped(c uint16) bool {
	return (c >= 'A' && c <= 'Z') || (c >= 'a' && c <= 'z') || (c >= '0' && c <= '9') ||
		c == '@' || c == '*' || c == '_' || c == '+' || c == '-' || c == '.' || c == '/'
}

// annexBEscape implements B.2.1.1 escape over UTF-16 code units.
func annexBEscape(s string) string {
	var b strings.Builder
	for _, c := range vm.StringToUTF16(s) {
		switch {
		case annexBEscapeUnescaped(c):
			b.WriteByte(byte(c))
		case c < 256:
			b.WriteByte('%')
			b.WriteByte(annexBHex[c>>4])
			b.WriteByte(annexBHex[c&0xF])
		default:
			b.WriteString("%u")
			b.WriteByte(annexBHex[(c>>12)&0xF])
			b.WriteByte(annexBHex[(c>>8)&0xF])
			b.WriteByte(annexBHex[(c>>4)&0xF])
			b.WriteByte(annexBHex[c&0xF])
		}
	}
	return b.String()
}

func annexBHexVal(c uint16) (uint16, bool) {
	switch {
	case c >= '0' && c <= '9':
		return c - '0', true
	case c >= 'a' && c <= 'f':
		return c - 'a' + 10, true
	case c >= 'A' && c <= 'F':
		return c - 'A' + 10, true
	}
	return 0, false
}

// annexBUnescape implements B.2.1.2 unescape over UTF-16 code units.
func annexBUnescape(s string) string {
	units := vm.StringToUTF16(s)
	out := make([]uint16, 0, len(units))
	hexRun := func(start, n int) (uint16, bool) {
		if start+n > len(units) {
			return 0, false
		}
		var v uint16
		for i := 0; i < n; i++ {
			d, ok := annexBHexVal(units[start+i])
			if !ok {
				return 0, false
			}
			v = v<<4 | d
		}
		return v, true
	}
	for k := 0; k < len(units); k++ {
		c := units[k]
		if c == '%' {
			if k+1 < len(units) && units[k+1] == 'u' {
				if v, ok := hexRun(k+2, 4); ok {
					out = append(out, v)
					k += 5
					continue
				}
			}
			if v, ok := hexRun(k+1, 2); ok {
				out = append(out, v)
				k += 2
				continue
			}
		}
		out = append(out, c)
	}
	return vm.UTF16ToString(out)
}

// defineAnnexBGlobalTypes declares escape / unescape for the checker.
func defineAnnexBGlobalTypes(ctx *TypeContext) error {
	fnType := types.NewSimpleFunction([]types.Type{types.String}, types.String)
	for _, name := range []string{"escape", "unescape"} {
		if err := ctx.DefineGlobal(name, fnType); err != nil {
			return err
		}
	}
	return nil
}

// defineAnnexBGlobals installs escape / unescape on the global object.
func defineAnnexBGlobals(ctx *RuntimeContext) error {
	vmInstance := ctx.VM
	argString := func(args []vm.Value) (string, error) {
		v := vm.Undefined
		if len(args) > 0 {
			v = args[0]
		}
		return getStringValueWithVM(vmInstance, v)
	}
	escapeFn := vm.NewNativeFunction(1, false, "escape", func(args []vm.Value) (vm.Value, error) {
		s, err := argString(args)
		if err != nil {
			return vm.Undefined, err
		}
		return vm.NewString(annexBEscape(s)), nil
	})
	if err := ctx.DefineGlobal("escape", escapeFn); err != nil {
		return err
	}
	unescapeFn := vm.NewNativeFunction(1, false, "unescape", func(args []vm.Value) (vm.Value, error) {
		s, err := argString(args)
		if err != nil {
			return vm.Undefined, err
		}
		return vm.NewString(annexBUnescape(s)), nil
	})
	return ctx.DefineGlobal("unescape", unescapeFn)
}
