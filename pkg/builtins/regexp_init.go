package builtins

import (
	"fmt"
	"strconv"
	"strings"
	"unicode"

	"github.com/nooga/paserati/pkg/types"
	"github.com/nooga/paserati/pkg/vm"
)

// encodeForRegExpEscape implements the EncodeForRegExpEscape abstract operation.
func encodeForRegExpEscape(c rune) string {
	// Step 1: SyntaxCharacter or U+002F (SOLIDUS)
	switch c {
	case '^', '$', '\\', '.', '*', '+', '?', '(', ')', '[', ']', '{', '}', '|', '/':
		return "\\" + string(c)
	}
	// Step 2: Table 64 control escapes
	switch c {
	case '\t':
		return "\\t"
	case '\n':
		return "\\n"
	case 0x0b: // vertical tab
		return "\\v"
	case '\f':
		return "\\f"
	case '\r':
		return "\\r"
	}
	// Step 3-5: otherPunctuators, WhiteSpace, LineTerminator, or surrogates
	isOtherPunct := false
	switch c {
	case ',', '-', '=', '<', '>', '#', '&', '!', '%', ':', ';', '@', '~', '\'', '`', '"':
		isOtherPunct = true
	}
	isSurrogate := c >= 0xD800 && c <= 0xDFFF
	isWSOrLT := false
	if !isOtherPunct && !isSurrogate {
		switch c {
		case 0x0020, 0x00A0, 0xFEFF: // WhiteSpace (non-control)
			isWSOrLT = true
		case 0x2028, 0x2029: // LineTerminator (non-control)
			isWSOrLT = true
		default:
			if unicode.Is(unicode.Zs, c) { // Unicode Space_Separator category
				isWSOrLT = true
			}
		}
	}
	if isOtherPunct || isWSOrLT || isSurrogate {
		return regexpUnicodeEscape(c)
	}
	// Step 6: Return UTF16EncodeCodePoint(c) as-is
	return string(c)
}

// regexpUnicodeEscape produces \xHH, \uHHHH, or \uHHHH\uHHHH for a code point.
func regexpUnicodeEscape(c rune) string {
	if c <= 0xFF {
		return fmt.Sprintf("\\x%02x", c)
	}
	if c <= 0xFFFF {
		return fmt.Sprintf("\\u%04x", c)
	}
	// Code point > 0xFFFF: encode as surrogate pair
	c -= 0x10000
	hi := 0xD800 + (c >> 10)
	lo := 0xDC00 + (c & 0x3FF)
	return fmt.Sprintf("\\u%04x\\u%04x", hi, lo)
}

// processReplacementPattern processes $ patterns in replacement strings
// $$ -> $
// $& -> matched substring
// $` -> portion before match
// $' -> portion after match
// $n -> nth capture group (1-9)
// $nn -> nth capture group (01-99)
// $<name> -> named capture group (names is the pattern's GroupNames; nil
//
//	when it has none, in which case "$<" is literal text)
func processReplacementPattern(str string, match []int, names []string, replacement string) string {
	var result strings.Builder
	i := 0
	for i < len(replacement) {
		if replacement[i] == '$' && i+1 < len(replacement) {
			switch replacement[i+1] {
			case '$':
				// $$ -> $
				result.WriteByte('$')
				i += 2
			case '<':
				// $<name> -> named capture. Per GetSubstitution it is literal
				// when the pattern has no named groups or the '>' is missing;
				// an unknown or unmatched name substitutes the empty string.
				end := strings.IndexByte(replacement[i+2:], '>')
				if names == nil || end < 0 {
					result.WriteByte('$')
					i++
					continue
				}
				name := replacement[i+2 : i+2+end]
				for k := 1; k < len(names) && 2*k+1 < len(match); k++ {
					if names[k] == name && match[2*k] >= 0 {
						result.WriteString(str[match[2*k]:match[2*k+1]])
						break
					}
				}
				i += 3 + end
			case '&':
				// $& -> matched substring
				result.WriteString(str[match[0]:match[1]])
				i += 2
			case '`':
				// $` -> portion before match
				result.WriteString(str[:match[0]])
				i += 2
			case '\'':
				// $' -> portion after match
				result.WriteString(str[match[1]:])
				i += 2
			default:
				// Check for $n or $nn (capture group reference)
				if replacement[i+1] >= '0' && replacement[i+1] <= '9' {
					// Try to parse two digits first
					numStr := string(replacement[i+1])
					endIdx := i + 2
					if i+2 < len(replacement) && replacement[i+2] >= '0' && replacement[i+2] <= '9' {
						numStr += string(replacement[i+2])
						endIdx = i + 3
					}
					if num, err := strconv.Atoi(numStr); err == nil {
						// Check if we have enough capture groups
						groupIdx := num * 2
						if groupIdx < len(match) && groupIdx > 0 {
							if match[groupIdx] >= 0 && match[groupIdx+1] >= 0 {
								result.WriteString(str[match[groupIdx]:match[groupIdx+1]])
							}
							i = endIdx
							continue
						}
						// If two-digit didn't work, try one digit
						if len(numStr) == 2 {
							num, _ = strconv.Atoi(string(replacement[i+1]))
							groupIdx = num * 2
							if groupIdx < len(match) && groupIdx > 0 {
								if match[groupIdx] >= 0 && match[groupIdx+1] >= 0 {
									result.WriteString(str[match[groupIdx]:match[groupIdx+1]])
								}
								i += 2
								continue
							}
						}
					}
					// If no valid group, output literally
					result.WriteByte('$')
					i++
				} else {
					// Unknown $ sequence, output literally
					result.WriteByte('$')
					i++
				}
			}
		} else {
			result.WriteByte(replacement[i])
			i++
		}
	}
	return result.String()
}

// namedGroupsObject builds the null-prototype `groups` object of a match at
// byte offsets loc - each named capture's text, undefined when it did not
// participate - or Undefined when the pattern has no named groups.
func namedGroupsObject(regex *vm.RegExpObject, str string, loc []int) vm.Value {
	names := regex.GroupNames()
	if names == nil {
		return vm.Undefined
	}
	groups := vm.NewObject(vm.Null)
	gobj := groups.AsPlainObject()
	for k := 1; k < len(names) && 2*k+1 < len(loc); k++ {
		if names[k] == "" {
			continue
		}
		// A name may belong to several groups in different alternatives;
		// at most one of them participates, and its capture is the value.
		if loc[2*k] == -1 {
			if !gobj.HasOwn(names[k]) {
				gobj.SetOwn(names[k], vm.Undefined)
			}
		} else {
			gobj.SetOwn(names[k], vm.NewString(str[loc[2*k]:loc[2*k+1]]))
		}
	}
	return groups
}

// buildRegExpExecResult builds the array RegExpBuiltinExec returns for a match
// whose capture spans are the byte-offset pairs loc: the captures themselves,
// then index/input/groups, and with the d flag an `indices` array holding a
// [start, end] code-unit pair (or undefined) per capture plus its own groups
// object (paserati#195). Both groups objects have a null prototype and hold
// the named captures in capture order, per spec.
func buildRegExpExecResult(regex *vm.RegExpObject, str string, loc []int) vm.Value {
	result := vm.NewArray()
	arr := result.AsArray()
	for i := 0; i < len(loc); i += 2 {
		if loc[i] == -1 {
			// Non-participating group: undefined (JavaScript semantics)
			arr.Append(vm.Undefined)
		} else {
			arr.Append(vm.NewString(str[loc[i]:loc[i+1]]))
		}
	}
	// index is JS-visible, so it is reported in code units even though loc
	// speaks bytes.
	arr.SetExecMeta(byteToUTF16Offset(str, loc[0]), str)

	names := regex.GroupNames()
	if names != nil {
		arr.SetExecGroups(namedGroupsObject(regex, str, loc))
	}

	if regex.HasIndices() {
		indices := vm.NewArray()
		iarr := indices.AsArray()
		for i := 0; i < len(loc); i += 2 {
			if loc[i] == -1 {
				iarr.Append(vm.Undefined)
				continue
			}
			pair := vm.NewArray()
			parr := pair.AsArray()
			parr.Append(vm.NumberValue(float64(byteToUTF16Offset(str, loc[i]))))
			parr.Append(vm.NumberValue(float64(byteToUTF16Offset(str, loc[i+1]))))
			iarr.Append(pair)
		}
		igroups := vm.Undefined
		if names != nil {
			igroups = vm.NewObject(vm.Null)
			gobj := igroups.AsPlainObject()
			for k := 1; k < len(names) && k < iarr.Length(); k++ {
				if names[k] == "" {
					continue
				}
				if v := iarr.Get(k); v.Type() != vm.TypeUndefined || !gobj.HasOwn(names[k]) {
					gobj.SetOwn(names[k], v)
				}
			}
		}
		iarr.SetOwn("groups", igroups)
		arr.SetExecIndices(indices)
	}
	return result
}

type RegExpInitializer struct{}

func (r *RegExpInitializer) Name() string {
	return "RegExp"
}

func (r *RegExpInitializer) Priority() int {
	return PriorityRegExp // After basic types
}

func (r *RegExpInitializer) InitTypes(ctx *TypeContext) error {
	_, execArray, err := defineMatchTypes(ctx)
	if err != nil {
		return err
	}
	// Create RegExp.prototype type with methods
	regexpProtoType := types.NewObjectType().
		WithProperty("source", types.String).
		WithProperty("flags", types.String).
		WithProperty("global", types.Boolean).
		WithProperty("ignoreCase", types.Boolean).
		WithProperty("multiline", types.Boolean).
		WithProperty("dotAll", types.Boolean).
		WithProperty("sticky", types.Boolean).
		WithProperty("unicode", types.Boolean).
		WithProperty("hasIndices", types.Boolean).
		WithProperty("unicodeSets", types.Boolean).
		WithProperty("lastIndex", types.Number).
		WithProperty("test", types.NewSimpleFunction([]types.Type{types.String}, types.Boolean)).
		WithProperty("exec", types.NewSimpleFunction([]types.Type{types.String}, types.NewUnionType(execArray, types.Null))).
		WithProperty("toString", types.NewSimpleFunction([]types.Type{}, types.String))

	// Register RegExp primitive prototype
	ctx.SetPrimitivePrototype("RegExp", regexpProtoType)

	// Create RegExp constructor type
	regexpCtorType := types.NewObjectType().
		WithSimpleCallSignature([]types.Type{}, types.RegExp).                                // RegExp() -> RegExp
		WithSimpleCallSignature([]types.Type{types.String}, types.RegExp).                    // RegExp(pattern) -> RegExp
		WithSimpleCallSignature([]types.Type{types.String, types.String}, types.RegExp).      // RegExp(pattern, flags) -> RegExp
		WithSimpleCallSignature([]types.Type{types.RegExp}, types.RegExp).                    // RegExp(regexObj) -> RegExp
		WithSimpleConstructSignature([]types.Type{}, types.RegExp).                           // new RegExp() -> RegExp
		WithSimpleConstructSignature([]types.Type{types.String}, types.RegExp).               // new RegExp(pattern) -> RegExp
		WithSimpleConstructSignature([]types.Type{types.String, types.String}, types.RegExp). // new RegExp(pattern, flags) -> RegExp
		WithSimpleConstructSignature([]types.Type{types.RegExp}, types.RegExp).               // new RegExp(regexObj) -> RegExp
		WithProperty("escape", types.NewSimpleFunction([]types.Type{types.String}, types.String)).
		WithProperty("prototype", regexpProtoType)

	return ctx.DefineGlobal("RegExp", regexpCtorType)
}

func (r *RegExpInitializer) InitRuntime(ctx *RuntimeContext) error {
	vmInstance := ctx.VM

	// Get Object.prototype for inheritance
	objectProto := vmInstance.ObjectPrototype

	// Create RegExp.prototype inheriting from Object.prototype
	regexpProto := vm.NewObject(objectProto).AsPlainObject()
	// The realm these built-ins belong to: their TypeErrors come from it,
	// and "is this %RegExp.prototype%" means this realm's (cross-realm
	// receivers are incompatible).
	regexpHomeRealm := vmInstance.CurrentRealm()

	// Add RegExp prototype methods
	rt := &regexpRT{vm: vmInstance, proto: regexpProto, getters: map[string]vm.Value{}}

	rt.execFn = vm.NewNativeFunction(1, false, "exec", unwindSafe(rt.exec))
	regexpProto.SetOwnNonEnumerable("exec", rt.execFn)
	regexpProto.SetOwnNonEnumerable("test", vm.NewNativeFunction(1, false, "test", unwindSafe(rt.test)))

	// RegExp.prototype.toString (22.2.6.17): generic over any object.
	regexpProto.SetOwnNonEnumerable("toString", vm.NewNativeFunction(0, false, "toString", func(args []vm.Value) (vm.Value, error) {
		rx := vmInstance.GetThis()
		if !isObjectLike(rx) {
			return vm.Undefined, vmInstance.NewTypeError("RegExp.prototype.toString called on incompatible receiver")
		}
		src, err := rt.get(rx, "source")
		if err != nil {
			return vm.Undefined, err
		}
		p, err := rt.toStr(src)
		if err != nil {
			return vm.Undefined, err
		}
		f, err := rt.flagsOf(rx)
		if err != nil {
			return vm.Undefined, err
		}
		return vm.NewString("/" + p + "/" + f), nil
	}))

	w, e, c := true, false, true // writable, not enumerable, configurable
	regexpProto.DefineOwnPropertyByKey(vm.NewSymbolKey(SymbolMatchAll), vm.NewNativeFunction(1, false, "[Symbol.matchAll]", unwindSafe(rt.matchAll)), &w, &e, &c)
	regexpProto.DefineOwnPropertyByKey(vm.NewSymbolKey(SymbolMatch), vm.NewNativeFunction(1, false, "[Symbol.match]", unwindSafe(rt.match)), &w, &e, &c)
	regexpProto.DefineOwnPropertyByKey(vm.NewSymbolKey(SymbolSearch), vm.NewNativeFunction(1, false, "[Symbol.search]", unwindSafe(rt.search)), &w, &e, &c)
	regexpProto.DefineOwnPropertyByKey(vm.NewSymbolKey(SymbolReplace), vm.NewNativeFunction(2, false, "[Symbol.replace]", unwindSafe(rt.replace)), &w, &e, &c)
	regexpProto.DefineOwnPropertyByKey(vm.NewSymbolKey(SymbolSplit), vm.NewNativeFunction(2, false, "[Symbol.split]", unwindSafe(rt.split)), &w, &e, &c)

	// %RegExpStringIteratorPrototype%.next lives on the prototype and checks
	// its receiver's internal slots (22.2.9.2.1).
	if vmInstance.RegExpStringIteratorPrototype.Type() == vm.TypeObject {
		vmInstance.RegExpStringIteratorPrototype.AsPlainObject().SetOwnNonEnumerable("next", vm.NewNativeFunction(0, false, "next", unwindSafe(rt.iterNext)))
	}

	// Create RegExp constructor function with properties
	var regexpCtor vm.Value
	regexpCtor = vm.NewConstructorWithProps(2, true, "RegExp", unwindSafe(func(args []vm.Value) (vm.Value, error) {
		// RegExp ( pattern, flags ) - 22.2.4.1
		pattern, flags := argAt(args, 0), argAt(args, 1)
		patternIsRegExp, err := rt.isRegExp(pattern)
		if err != nil {
			return vm.Undefined, err
		}
		newTarget := vm.Undefined
		if vmInstance.IsConstructorCall() {
			newTarget = vmInstance.GetNewTarget()
		}
		if newTarget.Type() == vm.TypeUndefined {
			newTarget = regexpCtor
			if patternIsRegExp && flags.Type() == vm.TypeUndefined {
				pc, err := rt.get(pattern, "constructor")
				if err != nil {
					return vm.Undefined, err
				}
				if pc == newTarget {
					return pattern, nil
				}
			}
		}
		var p, f vm.Value
		if pattern.IsRegExp() {
			existing := pattern.AsRegExpObject()
			p = vm.NewString(existing.GetSource())
			if flags.Type() == vm.TypeUndefined {
				f = vm.NewString(existing.GetFlags())
			} else {
				f = flags
			}
		} else if patternIsRegExp {
			if p, err = rt.get(pattern, "source"); err != nil {
				return vm.Undefined, err
			}
			if flags.Type() == vm.TypeUndefined {
				if f, err = rt.get(pattern, "flags"); err != nil {
					return vm.Undefined, err
				}
			} else {
				f = flags
			}
		} else {
			p, f = pattern, flags
		}
		// RegExpAlloc: the prototype is read from newTarget before the
		// pattern and flags are stringified.
		proto := vm.Undefined
		if newTarget != regexpCtor {
			pv, err := vmInstance.GetPrototypeFromConstructor(newTarget, "%RegExpPrototype%")
			if err != nil {
				return vm.Undefined, err
			}
			if pv.IsObject() {
				proto = pv
			}
		}
		// RegExpInitialize
		ps, fs := "", ""
		if p.Type() != vm.TypeUndefined {
			if ps, err = rt.toStr(p); err != nil {
				return vm.Undefined, err
			}
		}
		if f.Type() != vm.TypeUndefined {
			if fs, err = rt.toStr(f); err != nil {
				return vm.Undefined, err
			}
		}
		result, rerr := vm.NewRegExp(ps, fs)
		if rerr != nil {
			return vm.Undefined, vmInstance.NewSyntaxError(rerr.Error())
		}
		if proto.Type() != vm.TypeUndefined {
			result.AsRegExpObject().SetPrototype(proto)
		}
		if newTarget != regexpCtor {
			result.AsRegExpObject().LegacyFeaturesDisabled = true
		}
		return result, nil
	}))

	// Define flag accessor properties on RegExp.prototype per ECMAScript spec.
	// These are getter-only accessor properties (no setter), enumerable: false, configurable: true.
	{
		eFalse, cTrue := false, true

		// Helper to create a flag getter that validates this and returns the flag
		makeFlagGetter := func(name string, flagFn func(*vm.RegExpObject) bool) vm.Value {
			return vm.NewNativeFunction(0, false, "get "+name, func(args []vm.Value) (vm.Value, error) {
				thisVal := vmInstance.GetThis()
				// Per spec: if this is not an object, throw TypeError
				if !thisVal.IsObject() && !thisVal.IsRegExp() {
					return vm.Undefined, vmInstance.NewTypeErrorInRealm(regexpHomeRealm, "RegExp.prototype."+name+" getter called on non-object")
				}
				// Per spec: RegExp.prototype itself returns undefined for flag getters
				if thisVal.IsObject() && !thisVal.IsRegExp() {
					if thisVal.Type() == vm.TypeObject {
						protoObj := thisVal.AsPlainObject()
						if protoObj == regexpProto {
							return vm.Undefined, nil
						}
					}
					return vm.Undefined, vmInstance.NewTypeErrorInRealm(regexpHomeRealm, "RegExp.prototype."+name+" getter called on incompatible receiver")
				}
				regex := thisVal.AsRegExpObject()
				if regex == nil {
					return vm.Undefined, vmInstance.NewTypeErrorInRealm(regexpHomeRealm, "RegExp.prototype."+name+" getter called on incompatible receiver")
				}
				return vm.BooleanValue(flagFn(regex)), nil
			})
		}

		regexpProto.DefineAccessorProperty("global", makeFlagGetter("global", func(r *vm.RegExpObject) bool { return r.IsGlobal() }), true, vm.Undefined, false, &eFalse, &cTrue)
		regexpProto.DefineAccessorProperty("ignoreCase", makeFlagGetter("ignoreCase", func(r *vm.RegExpObject) bool { return r.IsIgnoreCase() }), true, vm.Undefined, false, &eFalse, &cTrue)
		regexpProto.DefineAccessorProperty("multiline", makeFlagGetter("multiline", func(r *vm.RegExpObject) bool { return r.IsMultiline() }), true, vm.Undefined, false, &eFalse, &cTrue)
		regexpProto.DefineAccessorProperty("dotAll", makeFlagGetter("dotAll", func(r *vm.RegExpObject) bool { return r.IsDotAll() }), true, vm.Undefined, false, &eFalse, &cTrue)
		regexpProto.DefineAccessorProperty("sticky", makeFlagGetter("sticky", func(r *vm.RegExpObject) bool { return r.IsSticky() }), true, vm.Undefined, false, &eFalse, &cTrue)
		regexpProto.DefineAccessorProperty("unicode", makeFlagGetter("unicode", func(r *vm.RegExpObject) bool { return strings.Contains(r.GetFlags(), "u") }), true, vm.Undefined, false, &eFalse, &cTrue)
		regexpProto.DefineAccessorProperty("hasIndices", makeFlagGetter("hasIndices", func(r *vm.RegExpObject) bool { return r.HasIndices() }), true, vm.Undefined, false, &eFalse, &cTrue)
		regexpProto.DefineAccessorProperty("unicodeSets", makeFlagGetter("unicodeSets", func(r *vm.RegExpObject) bool { return r.IsUnicodeSets() }), true, vm.Undefined, false, &eFalse, &cTrue)

		// source accessor
		sourceGetter := vm.NewNativeFunction(0, false, "get source", func(args []vm.Value) (vm.Value, error) {
			thisVal := vmInstance.GetThis()
			if !thisVal.IsRegExp() {
				if thisVal.Type() == vm.TypeObject && thisVal.AsPlainObject() == regexpProto {
					return vm.NewString("(?:)"), nil
				}
				return vm.Undefined, vmInstance.NewTypeErrorInRealm(regexpHomeRealm, "RegExp.prototype.source getter called on incompatible receiver")
			}
			return vm.NewString(escapeRegExpSource(thisVal.AsRegExpObject().GetSource())), nil
		})
		regexpProto.DefineAccessorProperty("source", sourceGetter, true, vm.Undefined, false, &eFalse, &cTrue)

		// flags accessor
		flagsGetter := vm.NewNativeFunction(0, false, "get flags", func(args []vm.Value) (vm.Value, error) {
			thisVal := vmInstance.GetThis()
			// Per spec: get RegExp.prototype.flags works on ANY object (reads boolean properties)
			if !thisVal.IsObject() && !thisVal.IsRegExp() && !thisVal.IsCallable() {
				return vm.Undefined, vmInstance.NewTypeErrorInRealm(regexpHomeRealm, "RegExp.prototype.flags getter called on non-object")
			}
			result := ""
			for _, fl := range []struct{ name, ch string }{
				{"hasIndices", "d"}, {"global", "g"}, {"ignoreCase", "i"}, {"multiline", "m"},
				{"dotAll", "s"}, {"unicode", "u"}, {"unicodeSets", "v"}, {"sticky", "y"},
			} {
				v, err := vmInstance.GetProperty(thisVal, fl.name)
				if err != nil {
					return vm.Undefined, err
				}
				if v.IsTruthy() {
					result += fl.ch
				}
			}
			return vm.NewString(result), nil
		})
		regexpProto.DefineAccessorProperty("flags", flagsGetter, true, vm.Undefined, false, &eFalse, &cTrue)
	}
	for _, name := range pristineAccessors {
		if g, _, _, _, ok := regexpProto.GetOwnAccessor(name); ok {
			rt.getters[name] = g
		}
	}

	// Set constructor property on RegExp.prototype to point to RegExp constructor
	regexpProto.SetOwnNonEnumerable("constructor", regexpCtor)
	if v, ok := regexpProto.GetOwn("constructor"); ok {
		w, e, c := true, false, true // writable, not enumerable, configurable
		regexpProto.DefineOwnProperty("constructor", v, &w, &e, &c)
	}

	// Register RegExp prototype in VM
	vmInstance.RegExpPrototype = vm.NewValueFromPlainObject(regexpProto)

	// Set up prototype relationship
	regexpCtorProps := regexpCtor.AsNativeFunctionWithProps()
	regexpCtorProps.Properties.DefineFixedProperty("prototype", vm.NewValueFromPlainObject(regexpProto))
	installRegExpAnnexB(vmInstance, rt, regexpCtor, regexpCtorProps.Properties, regexpProto)

	// RegExp.escape(string) - ES2025
	regexpCtorProps.Properties.SetOwnNonEnumerable("escape", vm.NewNativeFunction(1, false, "escape", func(args []vm.Value) (vm.Value, error) {
		if len(args) < 1 {
			return vm.Undefined, vmInstance.NewTypeError("RegExp.escape requires a string argument")
		}
		// Step 1: If S is not a String, throw a TypeError exception
		if args[0].Type() != vm.TypeString {
			if args[0].Type() == vm.TypeSymbol {
				return vm.Undefined, vmInstance.NewTypeError("Cannot convert a Symbol value to a string")
			}
			return vm.Undefined, vmInstance.NewTypeError("RegExp.escape requires a string argument")
		}
		s := args[0].ToString()

		var result strings.Builder
		isFirst := true
		for _, c := range s {
			if isFirst {
				isFirst = false
				// Step 4a: If first char is DecimalDigit or AsciiLetter, escape with \xHH
				if (c >= '0' && c <= '9') || (c >= 'a' && c <= 'z') || (c >= 'A' && c <= 'Z') {
					fmt.Fprintf(&result, "\\x%02x", c)
					continue
				}
			}
			// Step 4b: EncodeForRegExpEscape(c)
			result.WriteString(encodeForRegExpEscape(c))
		}
		return vm.NewString(result.String()), nil
	}))

	// Add get [Symbol.species] accessor — returns `this` (ES 21.2.4.2)
	speciesGetter := vm.NewNativeFunction(0, false, "get [Symbol.species]", func(args []vm.Value) (vm.Value, error) {
		return vmInstance.GetThis(), nil
	})
	speciesE, speciesC := false, true
	regexpCtorProps.Properties.DefineAccessorPropertyByKey(
		vm.NewSymbolKey(vmInstance.SymbolSpecies), speciesGetter, true, vm.Undefined, false, &speciesE, &speciesC,
	)
	rt.ctor = regexpCtor
	rt.species = speciesGetter

	return ctx.DefineGlobal("RegExp", regexpCtor)
}
