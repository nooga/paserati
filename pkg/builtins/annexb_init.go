package builtins

import (
	"strings"

	"github.com/nooga/paserati/pkg/types"
	"github.com/nooga/paserati/pkg/vm"
)

// Annex B (Additional ECMAScript Features for Web Browsers) built-ins:
// the String.prototype HTML methods (B.2.2.2 - B.2.2.14). The global
// escape / unescape functions (B.2.1) are in escape_init.go.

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
