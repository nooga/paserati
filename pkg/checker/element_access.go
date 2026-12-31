package checker

import (
	"fmt"
	"slices"
	"strconv"
	"strings"

	"github.com/nooga/paserati/pkg/parser"
	"github.com/nooga/paserati/pkg/types"
	"github.com/nooga/paserati/pkg/vm"
)

// The type of `o[k]` for a key that is one of several known names, or
// generic (tsc's getIndexedAccessType for an element access): the union of
// the members for a read, their intersection for a write, and T[K] for a key
// whose type is still open.

// elementAccessType is the type read from an object of type left at a key of
// type key. ok is false when the cases of checkIndexExpression decide.
func (c *Checker) elementAccessType(node *parser.IndexExpression, left, key types.Type) (t types.Type, ok bool) {
	key = c.keyType(key)
	if left == nil || left == types.Any || left == types.Unknown || key == types.Any {
		return nil, false
	}
	if isOpenKey(key) {
		return c.openElementAccess(node, left, key)
	}
	members := keysNamed(key)
	if members == nil {
		return nil, false
	}
	if left = c.openMembers(left); left == types.Any {
		return nil, false
	}
	if hasNull, hasUndefined, _ := nullishFacts(left); hasNull || hasUndefined {
		if len(members) == 1 {
			return nil, false
		}
		var usable bool
		if left, usable = c.stripNullishObject(node.Left, left); !usable {
			return types.Any, true
		}
	}
	parts := make([]types.Type, 0, len(members))
	missing := ""
	for _, m := range members {
		if part, found := c.keyedMember(left, m, 0); found {
			parts = append(parts, part)
		} else if missing == "" {
			missing = keyName(m)
			if missing == "" {
				return nil, false
			}
		}
	}
	if missing != "" {
		if len(members) == 1 && !isUnionOfObjects(left) {
			return nil, false
		}
		return c.missingElement(node, left, key, missing, parts), true
	}
	var flat []types.Type
	for _, part := range parts {
		if u, ok := part.(*types.UnionType); ok {
			flat = append(flat, u.Types...)
		} else {
			flat = append(flat, part)
		}
	}
	return types.NewUnionType(c.withoutBasedLiterals(flat)...), true
}

// missingElement reports a union key of which one name is not a member. The
// access is then any, except into a tuple, which is undefined past its end.
func (c *Checker) missingElement(node *parser.IndexExpression, left, key types.Type, name string, parts []types.Type) types.Type {
	if id, ok := node.Index.(*parser.Identifier); ok && id.StableKey == 0 {
		// FIXME: what a reassigned key was narrowed to is not always known
		// (`switch (k) { case "c": k = "a" }`).
		return types.Any
	}
	switch base := stripReadonlyArrays(c.apparentType(left)).(type) {
	case *types.ObjectType:
		if !base.Incomplete() && !c.hasOpaqueBase(base, 0) {
			c.reportImplicitAnyIndex(node, base, left.String(), name, key)
		}
	case *types.UnionType:
		if c.noImplicitAny {
			c.addErrorAtStart(node, "TS7053", fmt.Sprintf("Element implicitly has an 'any' type because expression of type '%s' can't be used to index type '%s'.\n  Property '%s' does not exist on type '%s'.", key.String(), left.String(), name, left.String()))
		}
	case *types.TupleType:
		if i, err := strconv.Atoi(name); err == nil && i >= 0 {
			c.reportTupleBounds(node, base, i)
			return types.NewUnionType(append(parts, types.Undefined)...)
		}
	}
	return types.Any
}

// elementWriteType is what may be assigned through target when its key is
// one of several names: a value every one of the members takes. nil when the
// key is a single name.
func (c *Checker) elementWriteType(target *parser.IndexExpression) types.Type {
	left, key := target.Left.GetComputedType(), target.Index.GetComputedType()
	if left == nil || key == nil {
		return nil
	}
	members := keysNamed(c.keyType(key))
	if len(members) < 2 {
		return nil
	}
	left = c.rel.GetWidenedType(types.RemoveNullishTypes(left))
	var parts []types.Type
	for _, m := range members {
		part, found := c.keyedMember(left, m, 0)
		if !found {
			return nil
		}
		if name := keyName(m); name != "" {
			if write, differs := c.propertyWriteType(left, name, 0); differs {
				part = write
			}
		}
		if part == types.Any {
			return types.Any
		}
		parts = append(parts, part)
	}
	return c.intersectWrites(parts)
}

// intersectWrites intersects what the members named by a union key take.
// undefined and null that all of them take are kept apart: distributing
// them over many optional members is exponential.
func (c *Checker) intersectWrites(parts []types.Type) types.Type {
	var common []types.Type
	for _, nullish := range []types.Type{types.Undefined, types.Null} {
		shared := true
		for _, p := range parts {
			shared = shared && slices.Contains(unionMembers(p), nullish)
		}
		if shared {
			common = append(common, nullish)
		}
	}
	if len(common) > 0 {
		for i, p := range parts {
			parts[i] = types.NewUnionType(slices.DeleteFunc(slices.Clone(unionMembers(p)), func(t types.Type) bool {
				return slices.Contains(common, t)
			})...)
		}
	}
	return types.NewUnionType(append(common, types.NewIntersectionType(parts...))...)
}

// keyType resolves what an index expression's type stands for: `keyof I`
// is the union of I's member names.
func (c *Checker) keyType(key types.Type) types.Type {
	if key == nil {
		return types.Any
	}
	key = c.settleType(key)
	if keyof, ok := key.(*types.KeyofType); ok && !isOpenKey(keyof) {
		if keys := c.computeKeyofType(keyof.OperandType); keys != nil {
			return keys
		}
	}
	return key
}

// isOpenKey reports whether a key type still names a type parameter: K,
// keyof T, T["k"], Extract<keyof T, string>, keyof T & string.
func isOpenKey(key types.Type) bool {
	switch tt := key.(type) {
	case *types.TypeParameterType:
		return tt.Parameter != nil
	case *types.KeyofType:
		return hasGenericKeyof(tt, 0)
	case *types.IndexedAccessType, *types.ConditionalType:
		return true
	case *types.IntersectionType:
		for _, m := range tt.Types {
			if isOpenKey(m) {
				return true
			}
		}
	case *types.UnionType:
		for _, m := range tt.Types {
			if isOpenKey(m) {
				return true
			}
		}
	}
	return false
}

// openElementAccess is left[key] for a key that is still open: the type
// T[K] when key is one of left's keys.
func (c *Checker) openElementAccess(node *parser.IndexExpression, left, key types.Type) (types.Type, bool) {
	hasNull, hasUndefined, rest := nullishFacts(left)
	if hasNull || hasUndefined {
		c.stripNullishObject(node.Left, left)
		if left = rest; left == types.Never {
			return types.Any, true
		}
	} else if tp, ok := left.(*types.TypeParameterType); ok && tp.Parameter != nil && tp.Parameter.Constraint != nil {
		c.stripNullishObject(node.Left, c.rel.GetWidenedType(left))
	}
	return c.openMember(left, key)
}

// openMember is the type left[key] for an open key that is one of left's.
func (c *Checker) openMember(left, key types.Type) (types.Type, bool) {
	if mapped, ok := left.(*types.MappedType); ok && mapped.NameType != nil {
		return nil, false // FIXME: the names a remapping lets through
	}
	if !c.rel.IsAssignable(key, &types.KeyofType{OperandType: left}) {
		if keys := c.computeKeyofType(left); keys == nil || !c.rel.IsAssignable(key, keys) {
			return nil, false
		}
	}
	access := &types.IndexedAccessType{ObjectType: left, IndexType: key}
	if mapped, ok := left.(*types.MappedType); ok && mapped.OptionalModifier != "-" {
		// `{ [P in C]: X }[K]` is X with P bound to K.
		if t := c.simplifiedIndexedAccess(access, 0); t != nil {
			return t, true
		}
	}
	return access, true
}

// keysNamed lists the names, or string and number, that a key type is made
// of; nil when it has any other part.
func keysNamed(key types.Type) []types.Type {
	switch tt := key.(type) {
	case *types.LiteralType:
		if tt.Value.Type() == vm.TypeString || tt.Value.IsNumber() {
			return []types.Type{tt}
		}
	case *types.EnumMemberType:
		return []types.Type{tt}
	case *types.EnumType:
		var members []types.Type
		for _, name := range tt.OrderedMemberNames() {
			members = append(members, tt.Members[name])
		}
		return members
	case *types.UnionType:
		var members []types.Type
		for _, m := range tt.Types {
			if m == types.String || m == types.Number {
				members = append(members, m)
				continue
			}
			ms := keysNamed(m)
			if ms == nil {
				return nil
			}
			members = append(members, ms...)
		}
		return members
	}
	return nil
}

// keyName is the property name a key names, "" for string and number.
func keyName(key types.Type) string {
	switch tt := key.(type) {
	case *types.LiteralType:
		return literalKeyName(tt)
	case *types.EnumMemberType:
		switch v := tt.Value.(type) {
		case string:
			return v
		case int:
			return strconv.Itoa(v)
		case float64:
			return jsNumberKey(v)
		}
	}
	return ""
}

// keyedMember is the member of obj one key names.
func (c *Checker) keyedMember(obj, key types.Type, depth int) (types.Type, bool) {
	if obj == nil || depth > 10 {
		return nil, false
	}
	name := keyName(key)
	if name == "" && key != types.String && key != types.Number {
		return nil, false
	}
	if mapped, ok := obj.(*types.MappedType); ok && mapped.NameType == nil && c.rel.IsAssignable(key, mapped.ConstraintType) {
		if t := c.simplifiedIndexedAccess(&types.IndexedAccessType{ObjectType: mapped, IndexType: key}, 0); t != nil {
			return t, true
		}
	}
	switch tt := c.apparentType(c.settleType(obj)).(type) {
	case *types.ReadonlyType:
		return c.keyedMember(tt.InnerType, key, depth+1)
	case *types.TypeParameterType, *types.IndexedAccessType, *types.ConditionalType:
		if base := c.baseConstraint(tt, 0); base != nil && base != tt && base != types.Unknown {
			return c.keyedMember(base, key, depth+1)
		}
		return nil, false
	case *types.UnionType:
		parts := make([]types.Type, 0, len(tt.Types))
		for _, m := range tt.Types {
			part, found := c.keyedMember(m, key, depth+1)
			if !found {
				return nil, false
			}
			parts = append(parts, part)
		}
		return types.NewUnionType(parts...), true
	case *types.IntersectionType:
		var parts []types.Type
		for _, m := range tt.Types {
			if part, found := c.keyedMember(m, key, depth+1); found {
				parts = append(parts, part)
			}
		}
		if len(parts) == 0 {
			return nil, false
		}
		return types.NewIntersectionType(parts...), true
	case *types.ArrayType:
		if key == types.Number || isNumericPropertyName(name) {
			return tt.ElementType, tt.ElementType != nil
		}
		return c.namedMember(tt, name)
	case *types.TupleType:
		if key == types.Number {
			return getTupleElementUnion(tt), true
		}
		if isNumericPropertyName(name) {
			t := c.computeIndexedAccessType(tt, &types.LiteralType{Value: vm.String(name)})
			return t, t != nil
		}
		return c.namedMember(tt, name)
	case *types.EnumType:
		if m, ok := tt.Members[name]; ok {
			return m, true
		}
		if key == types.Number || isNumericPropertyName(name) {
			return types.String, true // E[value] is the member's name
		}
		return nil, false
	case *types.ObjectType:
		return c.objectKeyedMember(tt, key, name)
	case *types.Primitive, *types.LiteralType:
		if c.rel.GetWidenedType(tt) == types.String && (key == types.Number || isNumericPropertyName(name)) {
			return types.String, true
		}
		if isNullish(tt) || tt == types.Any || tt == types.Unknown || tt == types.Never {
			return nil, false
		}
		return c.namedMember(tt, name)
	}
	return nil, false
}

func (c *Checker) objectKeyedMember(obj *types.ObjectType, key types.Type, name string) (types.Type, bool) {
	if name != "" {
		if t, exists := obj.EffectiveProperty(name); exists {
			return c.withOptionalUndefined(obj, name, t), t != nil
		}
	}
	numeric := key == types.Number || isNumericPropertyName(name)
	var byString types.Type
	for _, sig := range obj.IndexSigs() {
		switch {
		case sig.KeyType == types.Number && numeric && !sig.Synthetic:
			return sig.ValueType, sig.ValueType != nil
		case (sig.KeyType == types.String || sig.KeyType == types.Any) && byString == nil:
			byString = sig.ValueType
		}
	}
	if byString != nil {
		return byString, true
	}
	if name == "" {
		return nil, false
	}
	if obj.IsCallable() || obj.IsConstructable() {
		if t := c.env.GetPrimitivePrototypeMethodType("function", name); t != nil {
			return t, true
		}
	}
	if t := c.env.GetPrimitivePrototypeMethodType("object", name); t != nil {
		return t, true
	}
	if name == "constructor" || name == "prototype" && obj.IsConstructable() {
		return types.Any, true
	}
	return nil, false
}

// isUnionOfObjects reports whether t is a union of object types that have
// members: tsc gives the `{}` of `(options || {})` the others' members.
func isUnionOfObjects(t types.Type) bool {
	u, ok := t.(*types.UnionType)
	if !ok {
		return false
	}
	for _, m := range u.Types {
		if obj, ok := m.(*types.ObjectType); !ok || obj.Incomplete() || types.IsEmptyObjectType(obj) {
			return false
		}
	}
	return true
}

func (c *Checker) namedMember(t types.Type, name string) (types.Type, bool) {
	if name == "" {
		return nil, false
	}
	m := c.getPropertyTypeFromType(t, name, false)
	return m, m != nil && m != types.Never
}

// A reference `o[k]` is narrowed like `o.x` as long as k cannot change:
// a const, or a parameter or variable nothing assigns (tsc's
// isMatchingReference). markStableKeys finds the identifiers used as such
// keys, before checking.

type keyScope struct {
	outer *keyScope
	decls map[string]*keyDecl
}

type keyDecl struct {
	written bool
	uses    []*parser.Identifier
	id      int
}

func (s *keyScope) find(name string) *keyDecl {
	for ; s != nil; s = s.outer {
		if d := s.decls[name]; d != nil {
			return d
		}
	}
	return nil
}

func markStableKeys(program *parser.Program) {
	var all []*keyDecl
	newScope := func(outer *keyScope, names ...string) *keyScope {
		s := &keyScope{outer: outer, decls: map[string]*keyDecl{}}
		for _, name := range names {
			d := &keyDecl{id: len(all)}
			s.decls[name] = d
			all = append(all, d)
		}
		return s
	}
	blockScope := func(outer *keyScope, stmts []parser.Statement) *keyScope {
		var names []string
		for _, st := range stmts {
			names = append(names, parser.DeclaredNames(st)...)
		}
		return newScope(outer, names...)
	}
	paramNames := func(params []*parser.Parameter, rest *parser.RestParameter) []string {
		var names []string
		for _, p := range params {
			switch {
			case p == nil:
			case p.Name != nil:
				names = append(names, p.Name.Value)
			case p.Pattern != nil:
				parser.CollectPatternNames(p.Pattern, map[string]bool{}, &names)
			}
		}
		if rest != nil && rest.Name != nil {
			names = append(names, rest.Name.Value)
		}
		return names
	}
	scope := blockScope(nil, program.Statements)
	write := func(names map[string]bool) {
		for name := range names {
			if d := scope.find(name); d != nil {
				d.written = true
			}
		}
	}
	use := func(key parser.Expression) {
		if id, ok := key.(*parser.Identifier); ok {
			if d := scope.find(id.Value); d != nil {
				d.uses = append(d.uses, id)
			}
		}
	}
	var walk func(n parser.Node)
	walk = func(n parser.Node) {
		saved := scope
		defer func() { scope = saved }()
		switch w := n.(type) {
		case *parser.FunctionLiteral:
			scope = newScope(scope, paramNames(w.Parameters, w.RestParameter)...)
		case *parser.ArrowFunctionLiteral:
			scope = newScope(scope, paramNames(w.Parameters, w.RestParameter)...)
		case *parser.ShorthandMethod:
			scope = newScope(scope, paramNames(w.Parameters, w.RestParameter)...)
		case *parser.BlockStatement:
			scope = blockScope(scope, w.Statements)
		case *parser.ForStatement:
			if !isNilNode(w.Initializer) {
				scope = blockScope(scope, []parser.Statement{w.Initializer})
			}
		case *parser.ForOfStatement:
			scope = loopHeadScope(w.Variable, scope, blockScope, write)
		case *parser.ForInStatement:
			scope = loopHeadScope(w.Variable, scope, blockScope, write)
		case *parser.AssignmentExpression:
			if id, ok := w.Left.(*parser.Identifier); ok {
				write(map[string]bool{id.Value: true})
			}
		case *parser.UpdateExpression:
			if id, ok := w.Argument.(*parser.Identifier); ok {
				write(map[string]bool{id.Value: true})
			}
		case *parser.ArrayDestructuringAssignment, *parser.ObjectDestructuringAssignment:
			names := map[string]bool{}
			markSyntacticWrite(names)(n)
			write(names)
		case *parser.IndexExpression:
			use(w.Index)
		case *parser.OptionalIndexExpression:
			use(w.Index)
		}
		forEachChildInScope(n, walk)
	}
	walk(program)
	for _, d := range all {
		if d.written {
			continue
		}
		for _, id := range d.uses {
			id.StableKey = d.id + 1
		}
	}
}

func loopHeadScope(variable parser.Statement, scope *keyScope, declare func(*keyScope, []parser.Statement) *keyScope, write func(map[string]bool)) *keyScope {
	if isNilNode(variable) {
		return scope
	}
	if head, ok := variable.(*parser.ExpressionStatement); ok {
		names := map[string]bool{}
		markTargetWrite(names, head.Expression)
		write(names)
		return scope
	}
	return declare(scope, []parser.Statement{variable})
}

// narrowingKeyPart is how a key appears in the key of a narrowed reference:
// its name for `o["x"]`, `[k@n]` for `o[k]` with k declaration n; "" when the
// access cannot be narrowed.
func narrowingKeyPart(key parser.Expression) string {
	if name, ok := staticKeyName(key); ok {
		return name
	}
	if member, ok := key.(*parser.MemberExpression); ok {
		if e, ok := member.GetComputedType().(*types.EnumMemberType); ok {
			return keyName(e)
		}
	}
	if id, ok := key.(*parser.Identifier); ok && id.StableKey > 0 {
		return "[" + id.Value + "@" + strconv.Itoa(id.StableKey) + "]"
	}
	return ""
}

// staticKeyName is the property a literal key names: `o["x"]`, `t[0]`.
func staticKeyName(key parser.Expression) (string, bool) {
	if n, ok := key.(*parser.NumberLiteral); ok {
		return jsNumberKey(n.Value), true
	}
	return staticStringLiteralValue(key)
}

// narrowingPartType is the declared type of one step of a narrowed
// reference: the member name of t, or its element at `[k@n]`.
func (c *Checker) narrowingPartType(t types.Type, part string) types.Type {
	if !strings.HasPrefix(part, "[") {
		if isNumericPropertyName(part) {
			if m, found := c.keyedMember(types.RemoveNullishTypes(t), &types.LiteralType{Value: vm.String(part)}, 0); found {
				return m
			}
		}
		return c.refPropertyType(t, part, 0)
	}
	name, _, ok := strings.Cut(part[1:], "@")
	if !ok {
		return nil
	}
	key, _, found := c.env.Resolve(name)
	if !found || key == nil {
		return nil
	}
	key = c.keyType(key)
	t = types.RemoveNullishTypes(t)
	if t == nil || t == types.Never {
		return nil
	}
	if isOpenKey(key) {
		m, _ := c.openMember(t, key)
		return m
	}
	members := keysNamed(key)
	if key == types.String || key == types.Number {
		members = []types.Type{key}
	}
	var parts []types.Type
	for _, m := range members {
		part, found := c.keyedMember(t, m, 0)
		if !found {
			return nil
		}
		parts = append(parts, part)
	}
	if len(parts) == 0 {
		return nil
	}
	return types.NewUnionType(parts...)
}

// elementConstraint is the type whose members a value of type T[K] is known
// to have; any when that cannot be told.
func (c *Checker) elementConstraint(ia *types.IndexedAccessType) types.Type {
	if c.unknownElement(ia) {
		return ia
	}
	base := c.baseConstraint(ia, 0)
	if still, ok := base.(*types.IndexedAccessType); ok {
		base = c.knownElement(still)
	}
	switch base.(type) {
	case nil, *types.IndexedAccessType, *types.ConditionalType, *types.InferType, *types.KeyofType:
		return types.Any
	}
	if base == types.Unknown {
		return ia
	}
	return c.rel.GetWidenedType(base)
}

// knownElement is the union of the members ia's keys name, once neither its
// object nor its keys are open; otherwise ia.
func (c *Checker) knownElement(ia *types.IndexedAccessType) types.Type {
	keys := keysNamed(c.keyType(ia.IndexType))
	if len(keys) == 0 || isGenericObject(ia.ObjectType) {
		return ia
	}
	parts := make([]types.Type, 0, len(keys))
	for _, key := range keys {
		part, found := c.keyedMember(ia.ObjectType, key, 0)
		if !found {
			return ia
		}
		parts = append(parts, part)
	}
	return types.NewUnionType(parts...)
}

// openMembers replaces the T[K] that t is, or that an intersection t has,
// by what they are known to be, for reading a member or calling it.
func (c *Checker) openMembers(t types.Type) types.Type {
	switch tt := t.(type) {
	case *types.IndexedAccessType:
		return c.elementConstraint(tt)
	case *types.UnionType:
		changed := false
		members := make([]types.Type, len(tt.Types))
		for i, m := range tt.Types {
			members[i] = c.openMembers(m)
			changed = changed || members[i] != m
		}
		if changed {
			return types.NewUnionType(members...)
		}
	case *types.IntersectionType:
		var open, rest []types.Type
		for _, m := range tt.Types {
			if ia, ok := m.(*types.IndexedAccessType); ok {
				if known := c.elementConstraint(ia); known != types.Type(ia) || len(tt.Types) == 1 {
					open = append(open, known)
				}
			} else {
				rest = append(rest, m)
			}
		}
		if len(open)+len(rest) == len(tt.Types) && len(open) == 0 {
			return t
		}
		if len(rest) > 0 {
			// What a guard left of T[K] says all its constraint does.
			known := types.NewIntersectionType(rest...)
			if !slices.ContainsFunc(open, func(m types.Type) bool { return !c.rel.IsAssignable(known, m) }) {
				return known
			}
		}
		return types.NewIntersectionType(append(open, rest...)...)
	}
	return t
}

// anyValue is unknown as a union a guard can take members from.
func anyValue() types.Type {
	return types.NewUnionType(types.NewObjectType(), types.Null, types.Undefined)
}

// exposedElement is openMembers of t, with anyValue for a T[K] of which
// nothing is known.
func (c *Checker) exposedElement(t types.Type) types.Type {
	known := c.openMembers(t)
	if ia, ok := known.(*types.IndexedAccessType); ok && c.unknownElement(ia) {
		return anyValue()
	}
	return known
}

// accessIn is the T[K] that t is, or was before it was narrowed; nil for
// any other type.
func accessIn(t types.Type) *types.IndexedAccessType {
	var parts []types.Type
	switch tt := t.(type) {
	case *types.IndexedAccessType:
		return tt
	case *types.IntersectionType:
		parts = tt.Types
	case *types.UnionType:
		parts = tt.Types
	}
	var access *types.IndexedAccessType
	for _, m := range parts {
		in := accessIn(m)
		switch {
		case in == nil || in == access:
		case access != nil && !access.Equals(in):
			return nil
		default:
			access = in
		}
	}
	return access
}

// narrowOpenRef narrows a reference of type T[K] by narrowing what every
// T[K] is known to be: the reference is then `T[K] & narrowed`. narrow is
// the narrowing, run with the reference of that type; open is false when the
// reference has another type.
func (c *Checker) narrowOpenRef(ref string, narrow func() *Environment) (env *Environment, open bool) {
	if ref == "" || c.openRef == ref {
		return nil, false
	}
	member := strings.Contains(ref, ".")
	var t types.Type
	isConst := false
	if member {
		t = c.memberRefType(ref)
	} else {
		t, isConst, _ = c.env.Resolve(ref)
	}
	access := accessIn(t)
	if access == nil {
		return nil, false
	}
	base := c.openMembers(t)
	if ia, ok := base.(*types.IndexedAccessType); ok && c.unknownElement(ia) {
		base = anyValue()
	}
	if base == types.Any || base == t {
		return nil, false
	}
	savedEnv, savedRef, savedBase := c.env, c.openRef, c.openRefBase
	defer func() { c.env, c.openRef, c.openRefBase = savedEnv, savedRef, savedBase }()
	c.env = NewEnclosedEnvironment(savedEnv)
	c.openRef, c.openRefBase = ref, base
	if member {
		for k, v := range savedEnv.narrowings {
			c.env.narrowings[k] = v
		}
		c.env.narrowings[ref] = base
	} else {
		c.env.Define(ref, base, isConst)
	}
	if env = narrow(); env == nil {
		return nil, true
	}
	var narrowed types.Type
	if member {
		narrowed = env.narrowings[ref]
	} else {
		narrowed, _, _ = env.Resolve(ref)
	}
	if narrowed == nil {
		return nil, true
	}
	switch {
	case narrowed.Equals(base):
		narrowed = t
	case narrowed != types.Never:
		members := slices.Clone(unionMembers(narrowed))
		var nullish []types.Type
		members = slices.DeleteFunc(members, func(m types.Type) bool {
			if isNullish(m) {
				nullish = append(nullish, m)
			}
			return isNullish(m)
		})
		if len(members) > 0 {
			nullish = append([]types.Type{types.NewIntersectionType(access, types.NewUnionType(members...))}, nullish...)
		}
		narrowed = types.NewUnionType(nullish...)
	}
	if member {
		env.narrowings[ref] = narrowed
	} else {
		env.symbols[ref] = SymbolInfo{Type: narrowed, IsConst: isConst}
	}
	return env, true
}

// indexedWriteConstraint is the relation's IndexedWriteConstraint: the
// element a generic mapped type gives every key, or what the member of T's
// constraint takes under every key K may be (tsc relates a source to T[K]
// through getIndexedAccessType with AccessFlags.Writing).
func (c *Checker) indexedWriteConstraint(ia *types.IndexedAccessType) types.Type {
	if c.inIndexedConstraint || ofUnconstrainedMarker(ia) {
		return nil
	}
	c.inIndexedConstraint = true
	defer func() { c.inIndexedConstraint = false }()
	object := ia.ObjectType
	if inner, ok := object.(*types.IndexedAccessType); ok {
		if t := c.simplifiedIndexedAccess(inner, 0); t != nil {
			object = t
		}
	}
	if mapped, ok := object.(*types.MappedType); ok {
		value := c.simplifiedIndexedAccess(&types.IndexedAccessType{ObjectType: mapped, IndexType: ia.IndexType}, 0)
		if value != nil {
			return value
		}
	}
	base := c.baseConstraint(object, 0)
	index := c.keyType(c.baseConstraint(ia.IndexType, 0))
	keys := keysNamed(index)
	if index == types.String || index == types.Number {
		keys = []types.Type{index}
	}
	if base == nil || isGenericObject(base) || base == types.Any || base == types.Unknown || len(keys) == 0 {
		return nil
	}
	parts := make([]types.Type, 0, len(keys))
	for _, key := range keys {
		part, found := c.keyedMember(base, key, 0)
		if !found || isGenericObject(part) {
			return nil
		}
		parts = append(parts, part)
	}
	return c.intersectWrites(parts)
}

// openElement is the relation's OpenElement.
func (c *Checker) openElement(source *types.IndexedAccessType, target types.Type) bool {
	return !c.inIndexedConstraint && c.unknownElement(source) && isPlainType(target, 0)
}

// isPlainType reports whether t is known through and through: nothing in it
// is a type parameter or waits for one.
func isPlainType(t types.Type, depth int) bool {
	if t == nil {
		return true
	}
	if depth > 4 {
		return false
	}
	all := func(ts []types.Type) bool {
		return !slices.ContainsFunc(ts, func(t types.Type) bool { return !isPlainType(t, depth+1) })
	}
	switch tt := t.(type) {
	case *types.Primitive, *types.LiteralType, *types.EnumType, *types.EnumMemberType:
		return true
	case *types.UnionType:
		return all(tt.Types)
	case *types.IntersectionType:
		return all(tt.Types)
	case *types.ArrayType:
		return isPlainType(tt.ElementType, depth+1)
	case *types.TupleType:
		return tt.Variadic == nil && all(tt.ElementTypes) && isPlainType(tt.RestElementType, depth+1)
	case *types.ReadonlyType:
		return isPlainType(tt.InnerType, depth+1)
	case *types.ObjectType:
		if len(tt.GenericArgs) > 0 || tt.Instantiates != nil {
			return all(tt.GenericArgs)
		}
		if tt.ClassMeta != nil || isLazyBeyondSignatures(tt) || len(tt.Bases()) > 0 || tt.IsCallable() || tt.IsConstructable() {
			return false
		}
		for _, p := range tt.Props() {
			if !isPlainType(p, depth+1) {
				return false
			}
		}
		for _, sig := range tt.IndexSigs() {
			if !isPlainType(sig.ValueType, depth+1) {
				return false
			}
		}
		return true
	}
	return false
}

// unknownElement reports whether ia is a T[K] with T unconstrained.
func (c *Checker) unknownElement(ia *types.IndexedAccessType) bool {
	tp, ok := ia.ObjectType.(*types.TypeParameterType)
	if !ok || tp.Parameter == nil || tp.Parameter.Canonical || tp.ThisOf != nil {
		return false
	}
	if constraint := tp.Parameter.Constraint; constraint != nil && constraint != types.Any && constraint != types.Unknown {
		return false
	}
	return len(c.trueBranchConstraints[tp.Parameter]) == 0
}
