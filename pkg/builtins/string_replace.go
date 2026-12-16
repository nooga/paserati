package builtins

import (
	"strings"

	"github.com/nooga/paserati/pkg/vm"
	"github.com/nooga/paserati/pkg/wtf8"
)

// getMethodSym is GetMethod(v, sym): undefined when the property is
// undefined or null, a TypeError when it is anything else not callable.
func getMethodSym(vmi *vm.VM, v vm.Value, sym vm.Value, what string) (vm.Value, error) {
	vmi.EnterHelperCall()
	m, found, err := vmi.GetSymbolPropertyWithGetter(v, sym)
	vmi.ExitHelperCall()
	if err != nil {
		return vm.Undefined, err
	}
	if vmi.IsUnwinding() {
		return vm.Undefined, ErrVMUnwinding
	}
	if !found || m.Type() == vm.TypeUndefined || m.Type() == vm.TypeNull {
		return vm.Undefined, nil
	}
	if !m.IsCallable() {
		return vm.Undefined, vmi.NewTypeError(what + " is not a function")
	}
	return m, nil
}

// utf16IndexOf is StringIndexOf over code units.
func utf16IndexOf(s, search []uint16, from int) int {
	n, m := len(s), len(search)
	if m == 0 {
		if from <= n {
			return from
		}
		return -1
	}
	for i := from; i+m <= n; i++ {
		if s[i] != search[0] {
			continue
		}
		match := true
		for j := 1; j < m; j++ {
			if s[i+j] != search[j] {
				match = false
				break
			}
		}
		if match {
			return i
		}
	}
	return -1
}

// stringReplace implements String.prototype.replace (all = false) and
// String.prototype.replaceAll (all = true), 22.1.3.19-20.
func stringReplace(vmi *vm.VM, all bool, args []vm.Value) (vm.Value, error) {
	o := vmi.GetThis()
	name := "replace"
	if all {
		name = "replaceAll"
	}
	if err := requireObjectCoercible(vmi, o, name); err != nil {
		return vm.Undefined, err
	}
	rt := &regexpRT{vm: vmi}
	searchValue, replaceValue := argAt(args, 0), argAt(args, 1)
	if searchValue.Type() != vm.TypeUndefined && searchValue.Type() != vm.TypeNull {
		if all {
			isRE, err := rt.isRegExp(searchValue)
			if err != nil {
				return vm.Undefined, err
			}
			if isRE {
				flags, err := rt.get(searchValue, "flags")
				if err != nil {
					return vm.Undefined, err
				}
				if flags.Type() == vm.TypeUndefined || flags.Type() == vm.TypeNull {
					return vm.Undefined, vmi.NewTypeError("String.prototype.replaceAll called with a RegExp whose flags are " + flags.ToString())
				}
				fs, err := rt.toStr(flags)
				if err != nil {
					return vm.Undefined, err
				}
				if !strings.Contains(fs, "g") {
					return vm.Undefined, vmi.NewTypeError("String.prototype.replaceAll called with a non-global RegExp argument")
				}
			}
		}
		replacer, err := getMethodSym(vmi, searchValue, SymbolReplace, "Symbol.replace")
		if err != nil {
			return vm.Undefined, err
		}
		if replacer.Type() != vm.TypeUndefined {
			vmi.EnterHelperCall()
			res, err := vmi.Call(replacer, searchValue, []vm.Value{o, replaceValue})
			vmi.ExitHelperCall()
			if err != nil {
				return vm.Undefined, err
			}
			if vmi.IsUnwinding() {
				return vm.Undefined, ErrVMUnwinding
			}
			return res, nil
		}
	}
	str, err := rt.toStr(o)
	if err != nil {
		return vm.Undefined, err
	}
	searchString, err := rt.toStr(searchValue)
	if err != nil {
		return vm.Undefined, err
	}
	functional := replaceValue.IsCallable()
	var template string
	if !functional {
		if template, err = rt.toStr(replaceValue); err != nil {
			return vm.Undefined, err
		}
	}
	s16 := vm.StringToUTF16(str)
	search16 := vm.StringToUTF16(searchString)
	searchLength := len(search16)

	var positions []int
	if all {
		advanceBy := searchLength
		if advanceBy < 1 {
			advanceBy = 1
		}
		for p := utf16IndexOf(s16, search16, 0); p != -1; p = utf16IndexOf(s16, search16, p+advanceBy) {
			positions = append(positions, p)
		}
	} else if p := utf16IndexOf(s16, search16, 0); p != -1 {
		positions = []int{p}
	}
	if len(positions) == 0 {
		return vm.NewString(str), nil
	}

	var out strings.Builder
	endOfLastMatch := 0
	for _, p := range positions {
		out.WriteString(vm.UTF16ToString(s16[endOfLastMatch:p]))
		var replacement string
		if functional {
			replacement, err = rt.callReplacer(replaceValue, []vm.Value{vm.NewString(searchString), vm.NumberValue(float64(p)), vm.NewString(str)})
		} else {
			replacement, err = rt.getSubstitution(s16, searchString, p, nil, vm.Undefined, template)
		}
		if err != nil {
			return vm.Undefined, err
		}
		out.WriteString(replacement)
		endOfLastMatch = p + searchLength
	}
	if endOfLastMatch < len(s16) {
		out.WriteString(vm.UTF16ToString(s16[endOfLastMatch:]))
	}
	return vm.NewString(wtf8.JoinSurrogatePairs(out.String())), nil
}
