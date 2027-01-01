package checker

import (
	"slices"
	"strings"

	"github.com/nooga/paserati/pkg/parser"
	"github.com/nooga/paserati/pkg/types"
)

// discriminantAccess splits a property access by a known name into the object
// and the name. chained is true when the access itself is `?.`: it then reads
// undefined from a nullish object.
func discriminantAccess(expr parser.Expression) (object parser.Expression, prop string, chained, ok bool) {
	var key parser.Expression
	switch e := expr.(type) {
	case *parser.MemberExpression:
		object, key = e.Object, e.Property
	case *parser.OptionalChainingExpression:
		if e.Continuation != nil {
			return nil, "", false, false
		}
		object, key, chained = e.Object, e.Property, true
	case *parser.IndexExpression:
		if name, isLit := staticKeyName(e.Index); isLit {
			return e.Left, name, false, true
		}
	case *parser.OptionalIndexExpression:
		if name, isLit := staticKeyName(e.Index); isLit && e.Continuation == nil {
			return e.Object, name, true, true
		}
	}
	if id, isIdent := key.(*parser.Identifier); isIdent && object != nil {
		return object, id.Value, chained, true
	}
	return nil, "", false, false
}

// discriminantGuard is the guard `object.prop === value` puts on object, nil
// when object is not a reference.
func (c *Checker) discriminantGuard(access parser.Expression, value types.Type, negated bool) *TypeGuard {
	object, prop, chained, ok := discriminantAccess(access)
	if !ok {
		return nil
	}
	key := expressionToNarrowingKey(object)
	if key == "" {
		return nil
	}
	return &TypeGuard{
		VariableName:      key,
		IsNegated:         negated,
		DiscriminantProp:  prop,
		DiscriminantValue: value,
		Optional:          chained,
	}
}

// discriminantKeeps reports whether a union member can still be the object of
// a discriminant guard once the guard holds, or once it does not (tsc's
// narrowTypeByDiscriminant).
func (c *Checker) discriminantKeeps(member types.Type, guard *TypeGuard, holds bool) bool {
	propType, optional, exists := c.discriminantProperty(member, guard.DiscriminantProp)
	if isNullish(member) {
		if !guard.Optional {
			return true // `o!.p` and `o.p` say nothing about o being nullish
		}
		propType, exists = types.Undefined, true
	}
	if !exists {
		return !holds
	}
	if optional {
		propType = types.NewUnionType(propType, types.Undefined)
	}
	if guard.DiscriminantValue == falsyDiscriminant {
		if holds {
			return types.ExtractFalsyTypes(propType) != types.Never
		}
		return types.RemoveFalsyTypes(propType) != types.Never
	}
	if holds {
		return c.canHoldValue(propType, guard.DiscriminantValue)
	}
	// Only a property that can be nothing but the value rules a member out.
	for _, p := range unionMembers(propType) {
		if !isUnitType(p) || !c.canHoldValue(guard.DiscriminantValue, p) && !(isUnitType(guard.DiscriminantValue) && c.canHoldValue(p, guard.DiscriminantValue)) {
			return true
		}
	}
	return false
}

// canHoldValue reports whether a reference of type t can hold one of the unit
// types value is made of.
func (c *Checker) canHoldValue(t, value types.Type) bool {
	for _, v := range unionMembers(value) {
		if c.rel.IsAssignable(v, t) || slices.ContainsFunc(unionMembers(t), func(m types.Type) bool { return c.hasEnumValue(m, v) }) {
			return true
		}
	}
	return false
}

// hasEnumValue reports whether value is the literal member, one of an enum,
// stands for: `node.kind === "leaf"` can hold of Kind.Leaf, though the
// literal is not assignable to the member.
func (c *Checker) hasEnumValue(member, value types.Type) bool {
	_, isMember := member.(*types.EnumMemberType)
	_, isLiteral := value.(*types.LiteralType)
	return isMember && isLiteral && c.rel.IsAssignable(member, value)
}

func unionMembers(t types.Type) []types.Type {
	if u, ok := t.(*types.UnionType); ok {
		return u.Types
	}
	return []types.Type{t}
}

// filterByDiscriminant is the members of u a discriminant guard leaves, nil
// when no member is known to satisfy it.
func (c *Checker) filterByDiscriminant(u *types.UnionType, guard *TypeGuard, holds bool) types.Type {
	var kept []types.Type
	for _, m := range u.Types {
		if c.discriminantKeeps(m, guard, holds) {
			kept = append(kept, m)
		}
	}
	switch {
	case len(kept) > 0:
		return types.NewUnionType(kept...)
	case holds:
		return nil // likelier a property type we do not know than a real never
	}
	return types.Never
}

// chainReceivers are the operands that `?.` tests in an optional chain, the
// innermost first; none when expr is not one.
func chainReceivers(expr parser.Expression) []parser.Expression {
	var object parser.Expression
	switch e := expr.(type) {
	case *parser.OptionalChainingExpression:
		object = e.Object
	case *parser.OptionalIndexExpression:
		object = e.Object
	case *parser.OptionalCallExpression:
		object = e.Function
	default:
		return nil
	}
	return append(chainReceivers(object), object)
}

// chainContainment finds the optional chain a condition proves to have run to
// its end, so that nothing it tests with `?.` is nullish, and whether it
// proves that by holding or by failing (tsc's
// narrowTypeByOptionalChainContainment).
func (c *Checker) chainContainment(condition parser.Expression) (chain parser.Expression, whenHolds bool) {
	infix, ok := condition.(*parser.InfixExpression)
	if !ok {
		return nil, false
	}
	switch infix.Operator {
	case "instanceof":
		if chainReceivers(infix.Left) != nil {
			return infix.Left, true
		}
		return nil, false
	case "===", "==", "!==", "!=":
	default:
		return nil, false
	}
	equals := infix.Operator == "===" || infix.Operator == "=="
	loose := len(infix.Operator) == 2
	for _, side := range [][2]parser.Expression{{infix.Left, infix.Right}, {infix.Right, infix.Left}} {
		if typeof, isTypeof := side[0].(*parser.TypeofExpression); isTypeof {
			if text, isLit := staticStringLiteralValue(side[1]); isLit && chainReceivers(typeof.Operand) != nil {
				return typeof.Operand, equals == (text != "undefined")
			}
			continue
		}
		if chainReceivers(side[0]) == nil {
			continue
		}
		value := c.literalToType(side[1])
		if value == nil {
			value = side[1].GetComputedType()
		}
		if value == nil {
			continue
		}
		never, always := true, true // whether the value is a skipped chain's undefined
		for _, m := range unionMembers(value) {
			switch {
			case m == types.Undefined || m == types.Void || loose && m == types.Null:
				never = false
			case m == types.Any || m == types.Unknown || c.typeContainsTypeParameter(m):
				never, always = false, false
			default:
				always = false
			}
		}
		switch {
		case never:
			return side[0], equals
		case always:
			return side[0], !equals
		}
	}
	return nil, false
}

// narrowChainReceivers removes null and undefined from every operand chain
// tests with `?.`; nil when none of them had any.
func (c *Checker) narrowChainReceivers(chain parser.Expression) *Environment {
	saved := c.env
	defer func() { c.env = saved }()
	var narrowed *Environment
	for _, receiver := range chainReceivers(chain) {
		key := expressionToNarrowingKey(receiver)
		if key == "" {
			continue
		}
		member := strings.Contains(key, ".")
		var t types.Type
		var isConst bool
		if member {
			t = c.memberRefType(key)
		} else {
			t, isConst, _ = c.env.Resolve(key)
			if live, ok := c.overlayFor(key); ok {
				t = live
			}
		}
		if t == nil {
			continue
		}
		hasNull, hasUndefined, rest := nullishFacts(t)
		if !hasNull && !hasUndefined || rest == types.Never {
			continue
		}
		narrowed = NewEnclosedEnvironment(c.env)
		if member {
			narrowed.narrowings[key] = rest
		} else {
			narrowed.Define(key, rest, isConst)
		}
		c.env = narrowed
	}
	return narrowed
}

// applyChainGuard applies a guard whose condition also proves something about
// the operands of an optional chain: those first, then the guard proper.
func (c *Checker) applyChainGuard(guard *TypeGuard, holds bool, apply func(*TypeGuard) *Environment) *Environment {
	rest := *guard
	rest.Chain = nil
	var env *Environment
	if guard.ChainWhenHolds == holds {
		env = c.narrowChainReceivers(guard.Chain)
	}
	if rest.VariableName == "" {
		return env
	}
	saved := c.env
	defer func() { c.env = saved }()
	if env != nil {
		c.env = env
	}
	if narrowed := apply(&rest); narrowed != nil {
		return narrowed
	}
	return env
}

// isDiscriminant reports whether guard's property tells the members of its
// reference's union apart (tsc's isDiscriminantProperty): it differs between
// them, and in some member it is made of unit types only.
func (c *Checker) isDiscriminant(guard *TypeGuard) bool {
	return c.isDiscriminantOf(c.memberRefType(guard.VariableName), guard)
}

func (c *Checker) isDiscriminantOf(t types.Type, guard *TypeGuard) bool {
	union, ok := t.(*types.UnionType)
	if !ok {
		return false
	}
	var first types.Type
	unit, differs := false, false
	for _, m := range union.Types {
		if isNullish(m) {
			continue
		}
		t, optional, has := c.discriminantProperty(m, guard.DiscriminantProp)
		if !has {
			return false
		}
		if optional {
			t = types.NewUnionType(t, types.Undefined)
		}
		if first == nil {
			first = t
		} else if !c.typesEqual(first, t) {
			differs = true
		}
		unit = unit || !slices.ContainsFunc(unionMembers(t), func(p types.Type) bool {
			return !isUnitType(p) && p != types.Boolean
		})
	}
	return unit && differs
}

// discriminantTruthEnv narrows the object of a property access found truthy,
// or falsy, to the union members where the property can be; nil when that
// tells nothing.
func (c *Checker) discriminantTruthEnv(truthy bool, access parser.Expression) *Environment {
	guard := c.falsyDiscriminantGuard(access)
	if guard == nil {
		return nil
	}
	return c.truthEnv(truthy, guard)
}

// truthEnv applies guard, that a discriminant is falsy, or its opposite.
func (c *Checker) truthEnv(truthy bool, guard *TypeGuard) *Environment {
	key := guard.VariableName
	union, ok := c.memberRefType(key).(*types.UnionType)
	if !ok {
		return nil
	}
	narrowed := c.filterByDiscriminant(union, guard, !truthy)
	if narrowed == nil || narrowed == types.Never || c.typesEqual(narrowed, union) {
		return nil
	}
	env := NewEnclosedEnvironment(c.env)
	if strings.Contains(key, ".") {
		env.narrowings[key] = narrowed
		return env
	}
	_, isConst, found := c.env.Resolve(key)
	if !found || !env.Define(key, narrowed, isConst) {
		return nil
	}
	return env
}

// withMemberValue lets a discriminant guard on x (`x.p === "A"`) narrow the
// reference x.p too: p of the members of x left can still be a union.
func (c *Checker) withMemberValue(guard *TypeGuard) *TypeGuard {
	if union, ok := c.memberRefType(guard.VariableName).(*types.UnionType); ok && isUnitType(guard.DiscriminantValue) &&
		slices.ContainsFunc(union.Types, func(m types.Type) bool {
			t, optional, _ := c.discriminantProperty(m, guard.DiscriminantProp)
			_, isUnion := t.(*types.UnionType)
			return isUnion || optional
		}) {
		guard.Also = memberValueGuard(guard)
	}
	return guard
}

// constraintAlternatives is T & A | T & B for a type parameter T extends
// A | B, so that a discriminant tells its alternatives apart (tsc narrows the
// constraint, and only where the reference is read through it); T otherwise.
func constraintAlternatives(tp *types.TypeParameterType) types.Type {
	if tp.Parameter == nil {
		return tp
	}
	union, ok := tp.Parameter.Constraint.(*types.UnionType)
	if !ok {
		return tp
	}
	members := make([]types.Type, len(union.Types))
	for i, m := range union.Types {
		members[i] = types.NewIntersectionType(tp, m)
	}
	return types.NewUnionType(members...)
}

// memberTypeWithout is the type of a property access from which a guard has
// ruled out excluded (the else branch of `o.p === undefined`); nil when the
// property's type is not a union.
func (c *Checker) memberTypeWithout(node *parser.MemberExpression, excluded types.Type) types.Type {
	c.visit(node.Object)
	object := node.Object.GetComputedType()
	if object == nil {
		return nil
	}
	name := c.extractPropertyName(node.Property)
	var declared types.Type
	switch obj := c.rel.GetWidenedType(object).(type) {
	case *types.ObjectType:
		if t, found := obj.EffectiveProperty(name); found {
			declared = c.settleType(t)
			if obj.IsPropertyOptional(name) {
				declared = types.NewUnionType(declared, types.Undefined)
			}
		} else {
			declared = stringIndexValueType(obj)
		}
	case *types.UnionType, *types.MappedType:
		declared = c.refPropertyType(obj, name, 0)
	}
	remaining, ok := declared.(*types.UnionType)
	if !ok {
		return nil
	}
	gone := unionMembers(excluded)
	return types.NewUnionType(slices.DeleteFunc(slices.Clone(remaining.Types), func(m types.Type) bool {
		return slices.ContainsFunc(gone, m.Equals)
	})...)
}

// withinChain narrows what the operands of an optional chain see, until leave
// runs: they are evaluated only if object is not nullish (`x?.f(x.y)`).
func (c *Checker) withinChain(object parser.Expression, operands ...parser.Expression) (leave func()) {
	saved := c.env
	leave = func() { c.env = saved }
	root := referenceRoot(object)
	if root == "" {
		return leave
	}
	mentions := func(within parser.Node) bool {
		found := false
		forEachDescendant(within, func(n parser.Node) {
			if expr, ok := n.(parser.Expression); ok && !found {
				found = referenceRoot(expr) == root
			}
		})
		return found
	}
	mentioned := false
	stable := root == "this" || c.neverReassigned(root)
	for _, operand := range operands {
		if operand == nil || !mentions(operand) {
			continue
		}
		mentioned = true
		if !stable && closureMentions(operand, mentions) {
			return leave // it may run after an assignment
		}
	}
	if !mentioned {
		return leave
	}
	present := &parser.InfixExpression{Token: parser.GetTokenFromNode(object), Left: object, Operator: "!=", Right: &parser.NullLiteral{}}
	c.speculate(func() {
		if env := c.applyTypeNarrowingWithFallback(present); env != nil {
			c.env = env
		}
	})
	return leave
}

// closureMentions reports whether a function nested in node mentions what
// mentions looks for.
func closureMentions(node parser.Node, mentions func(parser.Node) bool) bool {
	found := false
	forEachDescendant(node, func(n parser.Node) {
		switch n.(type) {
		case *parser.FunctionLiteral, *parser.ArrowFunctionLiteral, *parser.ShorthandMethod:
			found = found || mentions(n)
		}
	})
	return found
}

// referenceRoot is the variable, or this, a chain of accesses starts from.
func referenceRoot(expr parser.Expression) string {
	for {
		switch e := expr.(type) {
		case *parser.Identifier:
			return e.Value
		case *parser.ThisExpression:
			return "this"
		case *parser.NonNullExpression:
			expr = e.Expression
		default:
			object, _, _, ok := discriminantAccess(expr)
			if !ok || object == nil {
				return ""
			}
			expr = object
		}
	}
}
