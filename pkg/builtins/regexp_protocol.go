package builtins

import (
	"math"
	"strconv"
	"strings"

	"github.com/nooga/paserati/pkg/vm"
	"github.com/nooga/paserati/pkg/wtf8"
)

// This file implements RegExp.prototype.exec/test and the string protocol
// methods (@@match, @@matchAll, @@replace, @@search, @@split) as ECMA-262
// 22.2.6 writes them: every flag, lastIndex and exec lookup goes through the
// object's ordinary [[Get]]/[[Set]], so a regexp-like object, a subclass, a
// patched exec, a lastIndex holding an object, or a non-writable lastIndex
// all behave as the spec says.
//
// Running that algorithm literally costs a property lookup and a result
// array per match. When none of it can be observed - the receiver is an
// unmodified RegExp instance inheriting from an unmodified RegExp.prototype
// and lastIndex is a writable number - each method takes a native fast path
// whose result is indistinguishable from the spec's. isPristine is the one
// gate for that.

// regexpRT carries the per-realm intrinsics the protocol methods compare
// against to decide whether the fast path is observable.
type regexpRT struct {
	vm     *vm.VM
	proto  *vm.PlainObject
	ctor   vm.Value
	execFn vm.Value
	// original getters of the accessors the algorithms read
	getters map[string]vm.Value
	species vm.Value
	// Annex B legacy static properties (RegExp.$1, RegExp.input, ...)
	legacy regexpLegacyStatics
}

// pristineAccessors are the RegExp.prototype accessors whose replacement
// would make the native fast paths observable.
var pristineAccessors = []string{"flags", "global", "unicode", "unicodeSets", "sticky", "hasIndices", "ignoreCase", "multiline", "dotAll"}

func isObjectLike(v vm.Value) bool { return v.IsObject() || v.IsCallable() }

// isPristine reports whether rx is a RegExp whose exec/flags/lastIndex
// handling cannot be observed, so the native fast path matches the spec.
func (r *regexpRT) isPristine(rx vm.Value) (*vm.RegExpObject, bool) {
	if !rx.IsRegExp() {
		return nil, false
	}
	re := rx.AsRegExpObject()
	if re == nil || re.HasCompileError() || !re.LastIndexWritable() || !re.LastIndexValue().IsNumber() {
		return nil, false
	}
	if p := re.GetPrototype(); p.Type() != vm.TypeUndefined {
		if p.Type() != vm.TypeObject || p.AsPlainObject() != r.proto {
			return nil, false
		}
	}
	if re.Properties != nil {
		if len(re.Properties.OwnPropertyNames()) > 0 || len(re.Properties.OwnSymbolKeys()) > 0 {
			return nil, false
		}
	}
	if v, ok := r.proto.GetOwn("exec"); !ok || v != r.execFn {
		return nil, false
	}
	for _, name := range pristineAccessors {
		g, _, _, _, ok := r.proto.GetOwnAccessor(name)
		if !ok || g != r.getters[name] {
			return nil, false
		}
	}
	return re, true
}

// speciesPristine reports whether SpeciesConstructor(rx, %RegExp%) is
// %RegExp% without running user code (rx must already be pristine).
func (r *regexpRT) speciesPristine() bool {
	if v, ok := r.proto.GetOwn("constructor"); !ok || v != r.ctor {
		return false
	}
	props := r.ctor.AsNativeFunctionWithProps().Properties
	g, _, _, _, ok := props.GetOwnAccessorByKey(vm.NewSymbolKey(r.vm.SymbolSpecies))
	return ok && g == r.species
}

// toStr is ToString with exceptions propagated.
func (r *regexpRT) toStr(v vm.Value) (string, error) {
	s, err := getStringValueWithVM(r.vm, v)
	if err != nil {
		return "", err
	}
	return wtf8.JoinSurrogatePairs(s), nil
}

// get is Get(O, P) with exceptions propagated.
func (r *regexpRT) get(o vm.Value, name string) (vm.Value, error) {
	return r.vm.GetProperty(o, name)
}

// set is Set(O, P, V, true): a failed write throws.
func (r *regexpRT) set(o vm.Value, name string, v vm.Value) error {
	if o.IsRegExp() && name == "lastIndex" {
		re := o.AsRegExpObject()
		if !re.LastIndexWritable() {
			return r.vm.NewTypeError("Cannot assign to read only property 'lastIndex' of object")
		}
		re.SetLastIndexValue(v)
		return nil
	}
	if o.Type() == vm.TypeObject {
		po := o.AsPlainObject()
		if _, s, _, _, ok := po.GetOwnAccessor(name); ok {
			if s.Type() == vm.TypeUndefined {
				return r.vm.NewTypeError("Cannot set property " + name + " which has only a getter")
			}
		} else if _, w, _, _, ok := po.GetOwnDescriptor(name); ok && !w {
			return r.vm.NewTypeError("Cannot assign to read only property '" + name + "' of object")
		}
	}
	return r.vm.SetProperty(o, name, v)
}

func (r *regexpRT) toLength(v vm.Value) (int, error) {
	return toLengthWithVM(r.vm, v)
}

// flagsOf is ToString(Get(rx, "flags")).
func (r *regexpRT) flagsOf(rx vm.Value) (string, error) {
	f, err := r.get(rx, "flags")
	if err != nil {
		return "", err
	}
	return r.toStr(f)
}

// advanceStringIndex is AdvanceStringIndex over code units.
func advanceStringIndex16(s []uint16, index int, unicode bool) int {
	if !unicode || index+1 >= len(s) {
		return index + 1
	}
	if c := s[index]; c >= 0xD800 && c <= 0xDBFF {
		if d := s[index+1]; d >= 0xDC00 && d <= 0xDFFF {
			return index + 2
		}
	}
	return index + 1
}

// builtinExecLoc is RegExpBuiltinExec (22.2.7.2) returning the byte-offset
// capture spans of the match in s, or nil. It reads and writes lastIndex as
// the spec does: ToLength on the stored value (valueOf runs), and a throwing
// Set when the property is non-writable.
func (r *regexpRT) builtinExecLoc(rx vm.Value, re *vm.RegExpObject, s string) ([]int, error) {
	if re.HasCompileError() {
		return nil, r.vm.NewSyntaxError("Invalid regular expression: " + re.GetCompileError())
	}
	lastIndex, err := r.toLength(re.LastIndexValue())
	if err != nil {
		return nil, err
	}
	global, sticky := re.IsGlobal(), re.IsSticky()
	if !global && !sticky {
		lastIndex = 0
	}
	if lastIndex > utf16Len(s) {
		if global || sticky {
			if err := r.set(rx, "lastIndex", vm.NumberValue(0)); err != nil {
				return nil, err
			}
		}
		return nil, nil
	}
	startByte := utf16ToByteOffset(s, lastIndex)
	var loc []int
	if startByte > 0 {
		loc = re.FindStringSubmatchIndexAt(s, startByte)
	} else {
		loc = re.FindStringSubmatchIndex(s)
	}
	if loc != nil && sticky && loc[0] != startByte {
		loc = nil
	}
	if loc == nil {
		if global || sticky {
			if err := r.set(rx, "lastIndex", vm.NumberValue(0)); err != nil {
				return nil, err
			}
		}
		return nil, nil
	}
	if global || sticky {
		if err := r.set(rx, "lastIndex", vm.NumberValue(float64(byteToUTF16Offset(s, loc[1])))); err != nil {
			return nil, err
		}
	}
	r.legacy.update(re, s, loc)
	return loc, nil
}

// builtinExec is RegExpBuiltinExec returning the match array or null.
func (r *regexpRT) builtinExec(rx vm.Value, re *vm.RegExpObject, s string) (vm.Value, error) {
	loc, err := r.builtinExecLoc(rx, re, s)
	if err != nil || loc == nil {
		return vm.Null, err
	}
	return buildRegExpExecResult(re, s, loc), nil
}

// regExpExec is RegExpExec (22.2.7.1).
func (r *regexpRT) regExpExec(rx vm.Value, s string) (vm.Value, error) {
	exec, err := r.get(rx, "exec")
	if err != nil {
		return vm.Undefined, err
	}
	if exec == r.execFn && rx.IsRegExp() {
		return r.builtinExec(rx, rx.AsRegExpObject(), s)
	}
	if exec.IsCallable() {
		r.vm.EnterHelperCall()
		result, err := r.vm.Call(exec, rx, []vm.Value{vm.NewString(s)})
		r.vm.ExitHelperCall()
		if err != nil {
			return vm.Undefined, err
		}
		if r.vm.IsUnwinding() {
			return vm.Undefined, ErrVMUnwinding
		}
		if result.Type() != vm.TypeNull && !isObjectLike(result) {
			return vm.Undefined, r.vm.NewTypeError("RegExp exec method returned something other than an Object or null")
		}
		return result, nil
	}
	if !rx.IsRegExp() {
		return vm.Undefined, r.vm.NewTypeError("RegExp.prototype.exec called on incompatible receiver")
	}
	return r.builtinExec(rx, rx.AsRegExpObject(), s)
}

// argString returns ToString(args[i]), undefined when absent.
func (r *regexpRT) argString(args []vm.Value, i int) (string, error) {
	v := vm.Undefined
	if i < len(args) {
		v = args[i]
	}
	return r.toStr(v)
}

// exec: RegExp.prototype.exec (22.2.6.2).
func (r *regexpRT) exec(args []vm.Value) (vm.Value, error) {
	rx := r.vm.GetThis()
	if !rx.IsRegExp() {
		return vm.Undefined, r.vm.NewTypeError("Method RegExp.prototype.exec called on incompatible receiver")
	}
	s, err := r.argString(args, 0)
	if err != nil {
		return vm.Undefined, err
	}
	return r.builtinExec(rx, rx.AsRegExpObject(), s)
}

// test: RegExp.prototype.test (22.2.6.16).
func (r *regexpRT) test(args []vm.Value) (vm.Value, error) {
	rx := r.vm.GetThis()
	if !isObjectLike(rx) {
		return vm.Undefined, r.vm.NewTypeError("Method RegExp.prototype.test called on incompatible receiver")
	}
	s, err := r.argString(args, 0)
	if err != nil {
		return vm.Undefined, err
	}
	if re, ok := r.isPristine(rx); ok {
		if !re.IsGlobal() && !re.IsSticky() {
			return vm.BooleanValue(re.MatchString(s)), nil
		}
		loc, err := r.builtinExecLoc(rx, re, s)
		if err != nil {
			return vm.Undefined, err
		}
		return vm.BooleanValue(loc != nil), nil
	}
	m, err := r.regExpExec(rx, s)
	if err != nil {
		return vm.Undefined, err
	}
	return vm.BooleanValue(m.Type() != vm.TypeNull), nil
}

// match: RegExp.prototype[@@match] (22.2.6.8).
func (r *regexpRT) match(args []vm.Value) (vm.Value, error) {
	rx := r.vm.GetThis()
	if !isObjectLike(rx) {
		return vm.Undefined, r.vm.NewTypeError("RegExp.prototype[@@match] called on non-object")
	}
	s, err := r.argString(args, 0)
	if err != nil {
		return vm.Undefined, err
	}
	if re, ok := r.isPristine(rx); ok && !re.IsSticky() {
		if !re.IsGlobal() {
			loc := re.FindStringSubmatchIndex(s)
			if loc == nil {
				return vm.Null, nil
			}
			return buildRegExpExecResult(re, s, loc), nil
		}
		re.SetLastIndex(0)
		matches := re.FindAllString(s, -1)
		if len(matches) == 0 {
			return vm.Null, nil
		}
		result := vm.NewArray()
		arr := result.AsArray()
		for _, m := range matches {
			arr.Append(vm.NewString(m))
		}
		return result, nil
	}

	flags, err := r.flagsOf(rx)
	if err != nil {
		return vm.Undefined, err
	}
	if !strings.Contains(flags, "g") {
		return r.regExpExec(rx, s)
	}
	fullUnicode := strings.ContainsAny(flags, "uv")
	if err := r.set(rx, "lastIndex", vm.NumberValue(0)); err != nil {
		return vm.Undefined, err
	}
	var s16 []uint16
	result := vm.NewArray()
	arr := result.AsArray()
	for n := 0; ; n++ {
		m, err := r.regExpExec(rx, s)
		if err != nil {
			return vm.Undefined, err
		}
		if m.Type() == vm.TypeNull {
			if n == 0 {
				return vm.Null, nil
			}
			return result, nil
		}
		v0, err := r.get(m, "0")
		if err != nil {
			return vm.Undefined, err
		}
		matchStr, err := r.toStr(v0)
		if err != nil {
			return vm.Undefined, err
		}
		arr.Append(vm.NewString(matchStr))
		if matchStr == "" {
			if err := r.bumpLastIndex(rx, s, &s16, fullUnicode); err != nil {
				return vm.Undefined, err
			}
		}
	}
}

// bumpLastIndex is the empty-match step shared by @@match, @@replace and
// the RegExp String Iterator: lastIndex = AdvanceStringIndex(S,
// ToLength(Get(rx, "lastIndex")), fullUnicode).
func (r *regexpRT) bumpLastIndex(rx vm.Value, s string, s16 *[]uint16, fullUnicode bool) error {
	li, err := r.get(rx, "lastIndex")
	if err != nil {
		return err
	}
	thisIndex, err := r.toLength(li)
	if err != nil {
		return err
	}
	if *s16 == nil {
		*s16 = vm.StringToUTF16(s)
	}
	next := advanceStringIndex16(*s16, thisIndex, fullUnicode)
	return r.set(rx, "lastIndex", vm.NumberValue(float64(next)))
}

// search: RegExp.prototype[@@search] (22.2.6.12).
func (r *regexpRT) search(args []vm.Value) (vm.Value, error) {
	rx := r.vm.GetThis()
	if !isObjectLike(rx) {
		return vm.Undefined, r.vm.NewTypeError("RegExp.prototype[@@search] called on non-object")
	}
	s, err := r.argString(args, 0)
	if err != nil {
		return vm.Undefined, err
	}
	prev, err := r.get(rx, "lastIndex")
	if err != nil {
		return vm.Undefined, err
	}
	zero := vm.NumberValue(0)
	if !sameValue(prev, zero) {
		if err := r.set(rx, "lastIndex", zero); err != nil {
			return vm.Undefined, err
		}
	}
	m, err := r.regExpExec(rx, s)
	if err != nil {
		return vm.Undefined, err
	}
	cur, err := r.get(rx, "lastIndex")
	if err != nil {
		return vm.Undefined, err
	}
	if !sameValue(cur, prev) {
		if err := r.set(rx, "lastIndex", prev); err != nil {
			return vm.Undefined, err
		}
	}
	if m.Type() == vm.TypeNull {
		return vm.NumberValue(-1), nil
	}
	return r.get(m, "index")
}

// speciesConstructor is SpeciesConstructor(rx, %RegExp%).
func (r *regexpRT) speciesConstructor(rx vm.Value) (vm.Value, error) {
	c, err := r.get(rx, "constructor")
	if err != nil {
		return vm.Undefined, err
	}
	if c.Type() == vm.TypeUndefined {
		return r.ctor, nil
	}
	if !isObjectLike(c) {
		return vm.Undefined, r.vm.NewTypeError("object.constructor is not an object")
	}
	r.vm.EnterHelperCall()
	sp, found, err := r.vm.GetSymbolPropertyWithGetter(c, r.vm.SymbolSpecies)
	r.vm.ExitHelperCall()
	if err != nil {
		return vm.Undefined, err
	}
	if r.vm.IsUnwinding() {
		return vm.Undefined, ErrVMUnwinding
	}
	if !found || sp.Type() == vm.TypeUndefined || sp.Type() == vm.TypeNull {
		return r.ctor, nil
	}
	if !r.vm.IsConstructor(sp) {
		return vm.Undefined, r.vm.NewTypeError("object.constructor[Symbol.species] is not a constructor")
	}
	return sp, nil
}

func (r *regexpRT) construct(c vm.Value, args []vm.Value) (vm.Value, error) {
	r.vm.EnterHelperCall()
	v, err := r.vm.Construct(c, args)
	r.vm.ExitHelperCall()
	if err != nil {
		return vm.Undefined, err
	}
	if r.vm.IsUnwinding() {
		return vm.Undefined, ErrVMUnwinding
	}
	return v, nil
}

// split: RegExp.prototype[@@split] (22.2.6.14).
func (r *regexpRT) split(args []vm.Value) (vm.Value, error) {
	rx := r.vm.GetThis()
	if !isObjectLike(rx) {
		return vm.Undefined, r.vm.NewTypeError("RegExp.prototype[@@split] called on non-object")
	}
	s, err := r.argString(args, 0)
	if err != nil {
		return vm.Undefined, err
	}
	limitArg := argAt(args, 1)
	toLim := func() (uint32, error) {
		if limitArg.Type() == vm.TypeUndefined {
			return math.MaxUint32, nil
		}
		n, err := toNumberWithVM(r.vm, limitArg)
		if err != nil {
			return 0, err
		}
		return toUint32(n), nil
	}

	if re, ok := r.isPristine(rx); ok && r.speciesPristine() {
		lim, err := toLim()
		if err != nil {
			return vm.Undefined, err
		}
		return splitFast(re, s, lim), nil
	}

	c, err := r.speciesConstructor(rx)
	if err != nil {
		return vm.Undefined, err
	}
	flags, err := r.flagsOf(rx)
	if err != nil {
		return vm.Undefined, err
	}
	unicodeMatching := strings.ContainsAny(flags, "uv")
	newFlags := flags
	if !strings.Contains(flags, "y") {
		newFlags += "y"
	}
	splitter, err := r.construct(c, []vm.Value{rx, vm.NewString(newFlags)})
	if err != nil {
		return vm.Undefined, err
	}
	result := vm.NewArray()
	arr := result.AsArray()
	lim, err := toLim()
	if err != nil {
		return vm.Undefined, err
	}
	if lim == 0 {
		return result, nil
	}
	if s == "" {
		z, err := r.regExpExec(splitter, s)
		if err != nil {
			return vm.Undefined, err
		}
		if z.Type() != vm.TypeNull {
			return result, nil
		}
		arr.Append(vm.NewString(s))
		return result, nil
	}
	s16 := vm.StringToUTF16(s)
	size := len(s16)
	p, q := 0, 0
	for q < size {
		if err := r.set(splitter, "lastIndex", vm.NumberValue(float64(q))); err != nil {
			return vm.Undefined, err
		}
		z, err := r.regExpExec(splitter, s)
		if err != nil {
			return vm.Undefined, err
		}
		if z.Type() == vm.TypeNull {
			q = advanceStringIndex16(s16, q, unicodeMatching)
			continue
		}
		li, err := r.get(splitter, "lastIndex")
		if err != nil {
			return vm.Undefined, err
		}
		e, err := r.toLength(li)
		if err != nil {
			return vm.Undefined, err
		}
		if e > size {
			e = size
		}
		if e == p {
			q = advanceStringIndex16(s16, q, unicodeMatching)
			continue
		}
		arr.Append(vm.NewString(vm.UTF16ToString(s16[p:q])))
		if uint32(arr.Length()) == lim {
			return result, nil
		}
		p = e
		zl, err := r.get(z, "length")
		if err != nil {
			return vm.Undefined, err
		}
		n, err := r.toLength(zl)
		if err != nil {
			return vm.Undefined, err
		}
		for i := 1; i < n; i++ {
			capV, err := r.get(z, strconv.Itoa(i))
			if err != nil {
				return vm.Undefined, err
			}
			arr.Append(capV)
			if uint32(arr.Length()) == lim {
				return result, nil
			}
		}
		q = p
	}
	arr.Append(vm.NewString(vm.UTF16ToString(s16[p:])))
	return result, nil
}

// splitFast is @@split for a pristine regexp: the splitter is a sticky copy
// that nothing can observe, so Go's own non-overlapping match scan gives the
// spec's result directly.
func splitFast(re *vm.RegExpObject, s string, limit uint32) vm.Value {
	result := vm.NewArray()
	arr := result.AsArray()
	if limit == 0 {
		return result
	}
	if s == "" {
		if !re.MatchString("") {
			arr.Append(vm.NewString(""))
		}
		return result
	}
	appendLimited := func(v vm.Value) bool {
		arr.Append(v)
		return uint32(arr.Length()) >= limit
	}
	p := 0
	for _, m := range re.FindAllStringSubmatchIndex(s, -1) {
		start, end := m[0], m[1]
		// The spec only attempts matches at q < size, and a zero-length
		// match at the current split point does not split.
		if start >= len(s) {
			break
		}
		if end == p {
			continue
		}
		if appendLimited(vm.NewString(s[p:start])) {
			return result
		}
		p = end
		for i := 2; i < len(m); i += 2 {
			capV := vm.Undefined
			if m[i] >= 0 {
				capV = vm.NewString(s[m[i]:m[i+1]])
			}
			if appendLimited(capV) {
				return result
			}
		}
	}
	arr.Append(vm.NewString(s[p:]))
	return result
}

// replace: RegExp.prototype[@@replace] (22.2.6.11).
func (r *regexpRT) replace(args []vm.Value) (vm.Value, error) {
	rx := r.vm.GetThis()
	if !isObjectLike(rx) {
		return vm.Undefined, r.vm.NewTypeError("RegExp.prototype[@@replace] called on non-object")
	}
	s, err := r.argString(args, 0)
	if err != nil {
		return vm.Undefined, err
	}
	replaceValue := argAt(args, 1)
	functional := replaceValue.IsCallable()
	var template string
	if !functional {
		if template, err = r.toStr(replaceValue); err != nil {
			return vm.Undefined, err
		}
	}

	if re, ok := r.isPristine(rx); ok && !re.IsSticky() {
		return r.replaceFast(re, s, functional, replaceValue, template)
	}

	flags, err := r.flagsOf(rx)
	if err != nil {
		return vm.Undefined, err
	}
	global := strings.Contains(flags, "g")
	fullUnicode := false
	if global {
		fullUnicode = strings.ContainsAny(flags, "uv")
		if err := r.set(rx, "lastIndex", vm.NumberValue(0)); err != nil {
			return vm.Undefined, err
		}
	}
	var s16 []uint16
	var results []vm.Value
	for {
		m, err := r.regExpExec(rx, s)
		if err != nil {
			return vm.Undefined, err
		}
		if m.Type() == vm.TypeNull {
			break
		}
		results = append(results, m)
		if !global {
			break
		}
		v0, err := r.get(m, "0")
		if err != nil {
			return vm.Undefined, err
		}
		matchStr, err := r.toStr(v0)
		if err != nil {
			return vm.Undefined, err
		}
		if matchStr == "" {
			if err := r.bumpLastIndex(rx, s, &s16, fullUnicode); err != nil {
				return vm.Undefined, err
			}
		}
	}

	if s16 == nil {
		s16 = vm.StringToUTF16(s)
	}
	lengthS := len(s16)
	var acc strings.Builder
	nextSourcePosition := 0
	for _, m := range results {
		rl, err := r.get(m, "length")
		if err != nil {
			return vm.Undefined, err
		}
		resultLength, err := r.toLength(rl)
		if err != nil {
			return vm.Undefined, err
		}
		nCaptures := resultLength - 1
		if nCaptures < 0 {
			nCaptures = 0
		}
		v0, err := r.get(m, "0")
		if err != nil {
			return vm.Undefined, err
		}
		matched, err := r.toStr(v0)
		if err != nil {
			return vm.Undefined, err
		}
		matchLength := utf16Len(matched)
		pv, err := r.get(m, "index")
		if err != nil {
			return vm.Undefined, err
		}
		pf, err := toNumberWithVM(r.vm, pv)
		if err != nil {
			return vm.Undefined, err
		}
		position := clampPosition(pf, lengthS)
		captures := make([]vm.Value, nCaptures)
		for n := 1; n <= nCaptures; n++ {
			capN, err := r.get(m, strconv.Itoa(n))
			if err != nil {
				return vm.Undefined, err
			}
			if capN.Type() != vm.TypeUndefined {
				cs, err := r.toStr(capN)
				if err != nil {
					return vm.Undefined, err
				}
				capN = vm.NewString(cs)
			}
			captures[n-1] = capN
		}
		namedCaptures, err := r.get(m, "groups")
		if err != nil {
			return vm.Undefined, err
		}
		var replacement string
		if functional {
			callArgs := make([]vm.Value, 0, nCaptures+4)
			callArgs = append(callArgs, vm.NewString(matched))
			callArgs = append(callArgs, captures...)
			callArgs = append(callArgs, vm.NumberValue(float64(position)), vm.NewString(s))
			if namedCaptures.Type() != vm.TypeUndefined {
				callArgs = append(callArgs, namedCaptures)
			}
			if replacement, err = r.callReplacer(replaceValue, callArgs); err != nil {
				return vm.Undefined, err
			}
		} else {
			if namedCaptures.Type() != vm.TypeUndefined {
				if namedCaptures, err = r.vm.ToObject(namedCaptures); err != nil {
					return vm.Undefined, err
				}
			}
			if replacement, err = r.getSubstitution(s16, matched, position, captures, namedCaptures, template); err != nil {
				return vm.Undefined, err
			}
		}
		if position >= nextSourcePosition {
			acc.WriteString(vm.UTF16ToString(s16[nextSourcePosition:position]))
			acc.WriteString(replacement)
			nextSourcePosition = position + matchLength
		}
	}
	if nextSourcePosition < lengthS {
		acc.WriteString(vm.UTF16ToString(s16[nextSourcePosition:]))
	}
	return vm.NewString(wtf8.JoinSurrogatePairs(acc.String())), nil
}

// clampPosition is max(min(ToIntegerOrInfinity(p), lengthS), 0).
func clampPosition(f float64, lengthS int) int {
	if f != f {
		return 0
	}
	f = math.Trunc(f)
	if f <= 0 {
		return 0
	}
	if f >= float64(lengthS) {
		return lengthS
	}
	return int(f)
}

func (r *regexpRT) callReplacer(fn vm.Value, args []vm.Value) (string, error) {
	r.vm.EnterHelperCall()
	res, err := r.vm.Call(fn, vm.Undefined, args)
	r.vm.ExitHelperCall()
	if err != nil {
		return "", err
	}
	if r.vm.IsUnwinding() {
		return "", ErrVMUnwinding
	}
	return r.toStr(res)
}

// replaceFast is @@replace for a pristine, non-sticky regexp.
func (r *regexpRT) replaceFast(re *vm.RegExpObject, s string, functional bool, fn vm.Value, template string) (vm.Value, error) {
	global := re.IsGlobal()
	if global {
		re.SetLastIndex(0)
	}
	if !functional && !strings.Contains(template, "$") {
		if global {
			return vm.NewString(wtf8.JoinSurrogatePairs(re.ReplaceAllLiteralString(s, template))), nil
		}
		m := re.FindStringSubmatchIndex(s)
		if m == nil {
			return vm.NewString(s), nil
		}
		return vm.NewString(wtf8.JoinSurrogatePairs(s[:m[0]] + template + s[m[1]:])), nil
	}
	var matches [][]int
	if global {
		matches = re.FindAllStringSubmatchIndex(s, -1)
	} else if m := re.FindStringSubmatchIndex(s); m != nil {
		matches = [][]int{m}
	}
	var out strings.Builder
	last := 0
	for _, m := range matches {
		out.WriteString(s[last:m[0]])
		if functional {
			callArgs := make([]vm.Value, 0, len(m)/2+3)
			callArgs = append(callArgs, vm.NewString(s[m[0]:m[1]]))
			for i := 2; i < len(m); i += 2 {
				if m[i] >= 0 {
					callArgs = append(callArgs, vm.NewString(s[m[i]:m[i+1]]))
				} else {
					callArgs = append(callArgs, vm.Undefined)
				}
			}
			callArgs = append(callArgs, vm.NumberValue(float64(byteToUTF16Offset(s, m[0]))), vm.NewString(s))
			if groups := namedGroupsObject(re, s, m); groups.Type() != vm.TypeUndefined {
				callArgs = append(callArgs, groups)
			}
			rep, err := r.callReplacer(fn, callArgs)
			if err != nil {
				return vm.Undefined, err
			}
			out.WriteString(rep)
		} else {
			out.WriteString(processReplacementPattern(s, m, re.GroupNames(), template))
		}
		last = m[1]
	}
	out.WriteString(s[last:])
	return vm.NewString(wtf8.JoinSurrogatePairs(out.String())), nil
}

// getSubstitution is GetSubstitution (22.1.3.19.1) over code units; named
// captures are read with [[Get]] and stringified with ToString.
func (r *regexpRT) getSubstitution(s16 []uint16, matched string, position int, captures []vm.Value, namedCaptures vm.Value, template string) (string, error) {
	var out strings.Builder
	m := len(captures)
	stringLength := len(s16)
	for i := 0; i < len(template); {
		c := template[i]
		if c != '$' || i+1 >= len(template) {
			out.WriteByte(c)
			i++
			continue
		}
		n := template[i+1]
		switch {
		case n == '$':
			out.WriteByte('$')
			i += 2
		case n == '&':
			out.WriteString(matched)
			i += 2
		case n == '`':
			out.WriteString(vm.UTF16ToString(s16[:position]))
			i += 2
		case n == '\'':
			tail := position + utf16Len(matched)
			if tail < stringLength {
				out.WriteString(vm.UTF16ToString(s16[tail:]))
			}
			i += 2
		case n >= '0' && n <= '9':
			digits := 1
			idx := int(n - '0')
			if i+2 < len(template) && template[i+2] >= '0' && template[i+2] <= '9' {
				two := idx*10 + int(template[i+2]-'0')
				if two >= 1 && two <= m {
					idx, digits = two, 2
				}
			}
			if idx < 1 || idx > m {
				out.WriteByte('$')
				i++
				continue
			}
			if capV := captures[idx-1]; capV.Type() != vm.TypeUndefined {
				out.WriteString(capV.ToString())
			}
			i += 1 + digits
		case n == '<':
			gtPos := strings.IndexByte(template[i+2:], '>')
			if namedCaptures.Type() == vm.TypeUndefined || gtPos < 0 {
				out.WriteString("$<")
				i += 2
				continue
			}
			groupName := template[i+2 : i+2+gtPos]
			capV, err := r.get(namedCaptures, groupName)
			if err != nil {
				return "", err
			}
			if capV.Type() != vm.TypeUndefined {
				cs, err := r.toStr(capV)
				if err != nil {
					return "", err
				}
				out.WriteString(cs)
			}
			i += 3 + gtPos
		default:
			out.WriteByte('$')
			i++
		}
	}
	return out.String(), nil
}

// regexpStringIterState is the internal slots of a RegExp String Iterator
// (22.2.9): [[IteratingRegExp]], [[IteratedString]], [[Global]],
// [[Unicode]], [[Done]].
type regexpStringIterState struct {
	rx          vm.Value
	s           string
	s16         []uint16
	global      bool
	fullUnicode bool
	done        bool
}

// matchAll: RegExp.prototype[@@matchAll] (22.2.6.9).
func (r *regexpRT) matchAll(args []vm.Value) (vm.Value, error) {
	rx := r.vm.GetThis()
	if !isObjectLike(rx) {
		return vm.Undefined, r.vm.NewTypeError("RegExp.prototype[@@matchAll] called on non-object")
	}
	s, err := r.argString(args, 0)
	if err != nil {
		return vm.Undefined, err
	}
	c, err := r.speciesConstructor(rx)
	if err != nil {
		return vm.Undefined, err
	}
	flags, err := r.flagsOf(rx)
	if err != nil {
		return vm.Undefined, err
	}
	matcher, err := r.construct(c, []vm.Value{rx, vm.NewString(flags)})
	if err != nil {
		return vm.Undefined, err
	}
	li, err := r.get(rx, "lastIndex")
	if err != nil {
		return vm.Undefined, err
	}
	lastIndex, err := r.toLength(li)
	if err != nil {
		return vm.Undefined, err
	}
	if err := r.set(matcher, "lastIndex", vm.NumberValue(float64(lastIndex))); err != nil {
		return vm.Undefined, err
	}
	it := vm.NewObject(r.vm.RegExpStringIteratorPrototype).AsPlainObject()
	it.SetInternalSlots(&regexpStringIterState{
		rx:          matcher,
		s:           s,
		global:      strings.Contains(flags, "g"),
		fullUnicode: strings.ContainsAny(flags, "uv"),
	})
	return vm.NewValueFromPlainObject(it), nil
}

func iterResult(vmInstance *vm.VM, v vm.Value, done bool) vm.Value {
	res := vm.NewObject(vmInstance.ObjectPrototype).AsPlainObject()
	res.SetOwn("value", v)
	res.SetOwn("done", vm.BooleanValue(done))
	return vm.NewValueFromPlainObject(res)
}

// iterNext: %RegExpStringIteratorPrototype%.next (22.2.9.2.1).
func (r *regexpRT) iterNext(args []vm.Value) (vm.Value, error) {
	o := r.vm.GetThis()
	var st *regexpStringIterState
	if o.Type() == vm.TypeObject {
		st, _ = o.AsPlainObject().InternalSlots().(*regexpStringIterState)
	}
	if st == nil {
		return vm.Undefined, r.vm.NewTypeError("%RegExpStringIteratorPrototype%.next called on incompatible receiver")
	}
	if st.done {
		return iterResult(r.vm, vm.Undefined, true), nil
	}
	m, err := r.regExpExec(st.rx, st.s)
	if err != nil {
		return vm.Undefined, err
	}
	if m.Type() == vm.TypeNull {
		st.done = true
		return iterResult(r.vm, vm.Undefined, true), nil
	}
	if !st.global {
		st.done = true
		return iterResult(r.vm, m, false), nil
	}
	v0, err := r.get(m, "0")
	if err != nil {
		return vm.Undefined, err
	}
	matchStr, err := r.toStr(v0)
	if err != nil {
		return vm.Undefined, err
	}
	if matchStr == "" {
		if err := r.bumpLastIndex(st.rx, st.s, &st.s16, st.fullUnicode); err != nil {
			return vm.Undefined, err
		}
	}
	return iterResult(r.vm, m, false), nil
}

// isRegExp is IsRegExp (7.2.8).
func (r *regexpRT) isRegExp(v vm.Value) (bool, error) {
	if !isObjectLike(v) {
		return false, nil
	}
	r.vm.EnterHelperCall()
	m, found, err := r.vm.GetSymbolPropertyWithGetter(v, SymbolMatch)
	r.vm.ExitHelperCall()
	if err != nil {
		return false, err
	}
	if r.vm.IsUnwinding() {
		return false, ErrVMUnwinding
	}
	if found && m.Type() != vm.TypeUndefined {
		return m.IsTruthy(), nil
	}
	return v.IsRegExp(), nil
}

// escapeRegExpSource is EscapeRegExpPattern (22.2.6.13.1): the source text
// that, put between slashes, reparses as the same pattern. "/" outside a
// class and line terminators are escaped; the empty pattern is "(?:)".
func escapeRegExpSource(src string) string {
	if src == "" {
		return "(?:)"
	}
	if !strings.ContainsAny(src, "/\n\r  ") {
		return src
	}
	var b strings.Builder
	inClass := false
	for i := 0; i < len(src); {
		c := src[i]
		switch {
		case c == '\\' && i+1 < len(src):
			// keep the escape, but a line terminator after it still has to
			// become an escape sequence
			b.WriteByte('\\')
			i++
			switch src[i] {
			case '\n':
				b.WriteByte('n')
				i++
			case '\r':
				b.WriteByte('r')
				i++
			default:
				if strings.HasPrefix(src[i:], " ") {
					b.WriteString("u2028")
					i += 3
				} else if strings.HasPrefix(src[i:], " ") {
					b.WriteString("u2029")
					i += 3
				} else {
					b.WriteByte(src[i])
					i++
				}
			}
			continue
		case c == '[':
			inClass = true
		case c == ']':
			inClass = false
		case c == '/' && !inClass:
			b.WriteString("\\/")
			i++
			continue
		case c == '\n':
			b.WriteString("\\n")
			i++
			continue
		case c == '\r':
			b.WriteString("\\r")
			i++
			continue
		case strings.HasPrefix(src[i:], " "):
			b.WriteString("\\u2028")
			i += 3
			continue
		case strings.HasPrefix(src[i:], " "):
			b.WriteString("\\u2029")
			i += 3
			continue
		}
		b.WriteByte(c)
		i++
	}
	return b.String()
}

// unwindSafe adapts a native that reports an exception already in flight as
// ErrVMUnwinding to the native-call convention, where that case returns
// (undefined, nil) and lets the VM's own unwinding carry the throw.
func unwindSafe(f func([]vm.Value) (vm.Value, error)) func([]vm.Value) (vm.Value, error) {
	return func(args []vm.Value) (vm.Value, error) {
		v, err := f(args)
		if err == ErrVMUnwinding {
			return vm.Undefined, nil
		}
		return v, err
	}
}
