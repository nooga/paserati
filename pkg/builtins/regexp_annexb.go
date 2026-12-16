package builtins

import (
	"strconv"

	"github.com/nooga/paserati/pkg/vm"
)

// regexpLegacyStatics holds the Annex B legacy RegExp static values
// ([[RegExpInput]], [[RegExpLastMatch]], ...). valid is false after a match
// by a RegExp whose legacy features are disabled (a subclass instance), in
// which case the getters throw, per InvalidateLegacyRegExpStaticProperties.
type regexpLegacyStatics struct {
	invalid bool
	input   string
	match   string
	left    string
	right   string
	parens  [9]string
	last    string
}

// update is UpdateLegacyRegExpStaticProperties, called after a successful
// RegExpBuiltinExec. loc holds byte offsets into s.
func (l *regexpLegacyStatics) update(re *vm.RegExpObject, s string, loc []int) {
	if re.LegacyFeaturesDisabled {
		*l = regexpLegacyStatics{invalid: true}
		return
	}
	group := func(i int) string {
		if 2*i+1 >= len(loc) || loc[2*i] < 0 {
			return ""
		}
		return s[loc[2*i]:loc[2*i+1]]
	}
	l.invalid = false
	l.input = s
	l.match = group(0)
	l.left = s[:loc[0]]
	l.right = s[loc[1]:]
	n := len(loc)/2 - 1
	for i := 0; i < 9; i++ {
		l.parens[i] = group(i + 1)
	}
	if n > 0 {
		l.last = group(n)
	} else {
		l.last = ""
	}
}

// installRegExpAnnexB defines RegExp.prototype.compile and the legacy static
// accessors on the RegExp constructor.
func installRegExpAnnexB(vmInstance *vm.VM, rt *regexpRT, regexpCtor vm.Value, ctorProps *vm.PlainObject, regexpProto *vm.PlainObject) {
	// B.2.4.1 RegExp.prototype.compile(pattern, flags)
	regexpProto.SetOwnNonEnumerable("compile", vm.NewNativeFunction(2, false, "compile", func(args []vm.Value) (vm.Value, error) {
		o := vmInstance.GetThis()
		if !o.IsRegExp() {
			return vm.Undefined, vmInstance.NewTypeError("RegExp.prototype.compile called on incompatible receiver")
		}
		re := o.AsRegExpObject()
		if re.LegacyFeaturesDisabled {
			return vm.Undefined, vmInstance.NewTypeError("RegExp.prototype.compile called on a RegExp subclass instance")
		}
		pattern, flags := vm.Undefined, vm.Undefined
		if len(args) > 0 {
			pattern = args[0]
		}
		if len(args) > 1 {
			flags = args[1]
		}
		var ps, fs string
		if pattern.IsRegExp() {
			if flags.Type() != vm.TypeUndefined {
				return vm.Undefined, vmInstance.NewTypeError("Cannot supply flags when constructing one RegExp from another")
			}
			src := pattern.AsRegExpObject()
			ps, fs = src.GetSource(), src.GetFlags()
		} else {
			var err error
			if pattern.Type() != vm.TypeUndefined {
				if ps, err = rt.toStr(pattern); err != nil {
					return vm.Undefined, err
				}
			}
			if flags.Type() != vm.TypeUndefined {
				if fs, err = rt.toStr(flags); err != nil {
					return vm.Undefined, err
				}
			}
		}
		if err := re.Reinitialize(ps, fs); err != nil {
			return vm.Undefined, vmInstance.NewSyntaxError(err.Error())
		}
		if err := rt.set(o, "lastIndex", vm.NumberValue(0)); err != nil {
			return vm.Undefined, err
		}
		return o, nil
	}))

	eFalse, cTrue := false, true
	checkThis := func(name string) error {
		if vmInstance.GetThis() != regexpCtor {
			return vmInstance.NewTypeError("RegExp." + name + " accessor called on incompatible receiver")
		}
		return nil
	}
	defineStatic := func(names []string, read func() string, writable bool) {
		for _, name := range names {
			name := name
			getter := vm.NewNativeFunction(0, false, "get "+name, func(args []vm.Value) (vm.Value, error) {
				if err := checkThis(name); err != nil {
					return vm.Undefined, err
				}
				if rt.legacy.invalid {
					return vm.Undefined, vmInstance.NewTypeError("RegExp." + name + " is not available")
				}
				return vm.NewString(read()), nil
			})
			setter := vm.Undefined
			if writable {
				setter = vm.NewNativeFunction(1, false, "set "+name, func(args []vm.Value) (vm.Value, error) {
					if err := checkThis(name); err != nil {
						return vm.Undefined, err
					}
					v := vm.Undefined
					if len(args) > 0 {
						v = args[0]
					}
					str, err := rt.toStr(v)
					if err != nil {
						return vm.Undefined, err
					}
					rt.legacy.input = str
					return vm.Undefined, nil
				})
			}
			ctorProps.DefineAccessorProperty(name, getter, true, setter, writable, &eFalse, &cTrue)
		}
	}
	defineStatic([]string{"input", "$_"}, func() string { return rt.legacy.input }, true)
	defineStatic([]string{"lastMatch", "$&"}, func() string { return rt.legacy.match }, false)
	defineStatic([]string{"lastParen", "$+"}, func() string { return rt.legacy.last }, false)
	defineStatic([]string{"leftContext", "$`"}, func() string { return rt.legacy.left }, false)
	defineStatic([]string{"rightContext", "$'"}, func() string { return rt.legacy.right }, false)
	for i := 1; i <= 9; i++ {
		i := i
		defineStatic([]string{"$" + strconv.Itoa(i)}, func() string { return rt.legacy.parens[i-1] }, false)
	}
}
