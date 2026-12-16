package builtins

import (
	"strings"

	"github.com/nooga/paserati/pkg/types"
	"github.com/nooga/paserati/pkg/vm"
)

// The Annex B global functions escape and unescape (ECMA-262 B.2.1). Real
// npm code still calls them, as globals, the way browsers and Node provide
// them.

const escapeHexDigits = "0123456789ABCDEF"

// escapeKeeps reports whether escape leaves code unit c as it is: ASCII
// letters, digits and @*_+-./ (B.2.1.1 step 4).
func escapeKeeps(c uint16) bool {
	return c < 128 && (c >= 'A' && c <= 'Z' || c >= 'a' && c <= 'z' || c >= '0' && c <= '9' ||
		strings.IndexByte("@*_+-./", byte(c)) >= 0)
}

// annexBEscape is escape(string) on the string's UTF-16 code units.
func annexBEscape(s string) string {
	var b strings.Builder
	for _, c := range vm.StringToUTF16(s) {
		switch {
		case escapeKeeps(c):
			b.WriteByte(byte(c))
		case c < 256:
			b.WriteByte('%')
			b.WriteByte(escapeHexDigits[c>>4])
			b.WriteByte(escapeHexDigits[c&0xF])
		default:
			b.WriteString("%u")
			for shift := 12; shift >= 0; shift -= 4 {
				b.WriteByte(escapeHexDigits[(c>>uint(shift))&0xF])
			}
		}
	}
	return b.String()
}

func escapeHexValue(c uint16) (uint16, bool) {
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

// escapeHexRun decodes the n hex digits of units starting at i.
func escapeHexRun(units []uint16, i, n int) (uint16, bool) {
	if i+n > len(units) {
		return 0, false
	}
	var v uint16
	for _, c := range units[i : i+n] {
		d, ok := escapeHexValue(c)
		if !ok {
			return 0, false
		}
		v = v<<4 | d
	}
	return v, true
}

// annexBUnescape is unescape(string): %uXXXX and %XX become the code unit
// they spell; anything else, a malformed escape included, is kept.
func annexBUnescape(s string) string {
	units := vm.StringToUTF16(s)
	out := make([]uint16, 0, len(units))
	for i := 0; i < len(units); i++ {
		c := units[i]
		if c == '%' {
			if i+1 < len(units) && units[i+1] == 'u' {
				if v, ok := escapeHexRun(units, i+2, 4); ok {
					out = append(out, v)
					i += 5
					continue
				}
			}
			if v, ok := escapeHexRun(units, i+1, 2); ok {
				out = append(out, v)
				i += 2
				continue
			}
		}
		out = append(out, c)
	}
	return vm.UTF16ToString(out)
}

// defineAnnexBEscapeTypes declares escape and unescape for the checker.
func defineAnnexBEscapeTypes(ctx *TypeContext) error {
	fnType := types.NewSimpleFunction([]types.Type{types.String}, types.String)
	for _, name := range []string{"escape", "unescape"} {
		if err := ctx.DefineGlobal(name, fnType); err != nil {
			return err
		}
	}
	return nil
}

// defineAnnexBEscape installs escape and unescape on the global object.
func defineAnnexBEscape(ctx *RuntimeContext) error {
	vmInstance := ctx.VM
	for name, fn := range map[string]func(string) string{"escape": annexBEscape, "unescape": annexBUnescape} {
		fn := fn
		native := vm.NewNativeFunction(1, false, name, func(args []vm.Value) (vm.Value, error) {
			arg := vm.Undefined
			if len(args) > 0 {
				arg = args[0]
			}
			s, err := getStringValueWithVM(vmInstance, arg)
			if err != nil {
				return vm.Undefined, err
			}
			return vm.NewString(fn(s)), nil
		})
		if err := ctx.DefineGlobal(name, native); err != nil {
			return err
		}
	}
	return nil
}
