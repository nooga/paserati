package checker

import (
	"slices"

	"github.com/nooga/paserati/pkg/parser"
	"github.com/nooga/paserati/pkg/types"
)

// Inferred type predicates (TypeScript 5.5): a function without a return
// annotation whose single return is a condition on a parameter that is true
// exactly when the parameter has a narrower type is a type guard, so that
// `rs.filter(r => r.status === "fulfilled")` narrows its result.

// predicateSite is the return a function being checked may infer a predicate
// from, and the predicate once that return has been checked.
type predicateSite struct {
	result parser.Expression
	params []*parser.Parameter
	found  *types.TypePredicateType
}

// enterPredicateSite makes the function about to be checked the one a
// predicate is inferred for (none when it cannot have one, tsc's
// getTypePredicateFromBody), until leave runs. enterConditionScope comes
// first: only parameters the body never assigns count.
func (c *Checker) enterPredicateSite(params []*parser.Parameter, body parser.Node, inferring bool) (leave func()) {
	outer := c.predicateSite
	c.predicateSite = nil
	if inferring && slices.ContainsFunc(params, c.canBePredicateParameter) {
		if result := c.soleReturnedExpression(body); result != nil {
			c.predicateSite = &predicateSite{result: result, params: params}
		}
	}
	return func() { c.predicateSite = outer }
}

func (c *Checker) canBePredicateParameter(p *parser.Parameter) bool {
	return p != nil && p.Name != nil && !p.IsThis && !p.IsDestructuring && p.Pattern == nil && p.SourcePattern == nil && c.stableParams[p.Name.Value]
}

// soleReturnedExpression is the expression body, or the value of the only
// return statement of a block whose end cannot be reached; nil otherwise.
func (c *Checker) soleReturnedExpression(body parser.Node) parser.Expression {
	block, isBlock := body.(*parser.BlockStatement)
	if !isBlock {
		expr, _ := body.(parser.Expression)
		return expr
	}
	if block == nil {
		return nil
	}
	var result parser.Expression
	returns := 0
	var walk func(parser.Node)
	walk = func(n parser.Node) {
		switch s := n.(type) {
		case *parser.FunctionLiteral, *parser.ArrowFunctionLiteral, *parser.ShorthandMethod, *parser.MethodDefinition, *parser.ClassDeclaration, *parser.ClassExpression:
			return
		case *parser.ReturnStatement:
			returns++
			result = s.ReturnValue
		}
		forEachChildInScope(n, walk)
	}
	walk(block)
	if returns != 1 || isNilNode(result) || c.endReachable(block) {
		return nil
	}
	return result
}

// notePredicate infers the predicate of the function being checked once
// result, one of its returned expressions, has been checked where it stands.
func (c *Checker) notePredicate(result parser.Expression) {
	site := c.predicateSite
	if site == nil || site.result != result {
		return
	}
	site.found = nil
	if !isBooleanResult(result.GetComputedType()) {
		return
	}
	cond := stripSatisfies(result)
	for _, p := range site.params {
		if !c.canBePredicateParameter(p) {
			continue
		}
		if t := c.predicateTypeOf(p.Name.Value, cond); t != nil {
			site.found = &types.TypePredicateType{ParameterName: p.Name.Value, Type: t}
			return
		}
	}
}

// withPredicate is the return type of the function being checked: the
// predicate inferred for it in place of boolean.
func (c *Checker) withPredicate(returned types.Type) types.Type {
	if site := c.predicateSite; site != nil && site.found != nil {
		return site.found
	}
	return returned
}

// isBooleanResult reports whether t is boolean, not just one of its literals.
func isBooleanResult(t types.Type) bool {
	if pred, ok := t.(*types.TypePredicateType); ok {
		return !pred.Asserts
	}
	canBeTrue, canBeFalse := false, false
	for _, m := range unionMembers(t) {
		if m == types.Boolean {
			canBeTrue, canBeFalse = true, true
			continue
		}
		lit, ok := m.(*types.LiteralType)
		if !ok || !lit.Value.IsBoolean() {
			return false
		}
		if lit.Value.IsTruthy() {
			canBeTrue = true
		} else {
			canBeFalse = true
		}
	}
	return canBeTrue && canBeFalse
}

func stripSatisfies(expr parser.Expression) parser.Expression {
	for {
		s, ok := expr.(*parser.SatisfiesExpression)
		if !ok {
			return expr
		}
		expr = s.Expression
	}
}

// predicateTypeOf is the T of `name is T` when cond is true if and only if
// the parameter is a T, nil when there is none (tsc's
// checkIfExpressionRefinesParameter).
func (c *Checker) predicateTypeOf(name string, cond parser.Expression) types.Type {
	declared := c.env.ResolveDeclaredType(name)
	if declared == nil || isBooleanResult(declared) {
		return nil
	}
	whenTrue := c.refineBy(name, nil, cond, true)
	if whenTrue == nil || whenTrue == types.Never || isNarrowingMarker(whenTrue) || c.typesEqual(whenTrue, declared) {
		return nil
	}
	// A caller may pass a T for which cond is false: then the else branch
	// would wrongly rule T out.
	if !c.ruledOut(name, whenTrue, cond, false) {
		return nil
	}
	return whenTrue
}

// refineBy is the type of the variable name, taken to be t (its current type
// when t is nil), after cond held, or did not.
func (c *Checker) refineBy(name string, t types.Type, cond parser.Expression, holds bool) types.Type {
	outer := c.env
	defer func() { c.env = outer }()
	if t != nil {
		c.env = c.envWith(name, t)
	}
	cond = c.resolveAliasedCondition(stripSatisfies(cond))
	for {
		prefix, ok := cond.(*parser.PrefixExpression)
		if !ok || prefix.Operator != "!" {
			break
		}
		cond, holds = c.resolveAliasedCondition(stripSatisfies(prefix.Right)), !holds
	}
	var env *Environment
	if holds {
		env = c.applyTypeNarrowingWithFallback(cond)
	} else if env = c.invertedConditionEnv(cond); env == nil {
		env = c.memberDiscriminantElse(cond)
	}
	if env == nil {
		env = c.env
	}
	refined, _, _ := env.Resolve(name)
	return refined
}

// envWith is the current scope with name bound to t.
func (c *Checker) envWith(name string, t types.Type) *Environment {
	env := NewEnclosedEnvironment(c.env)
	env.Define(name, t, false)
	return env
}

// ruledOut reports whether cond being holds is impossible for every value of
// type t the variable name can have. It answers false when unsure: a
// predicate is then not inferred.
func (c *Checker) ruledOut(name string, t types.Type, cond parser.Expression, holds bool) bool {
	if t == types.Never {
		return true
	}
	if t == nil || t == types.Any || t == types.Unknown {
		return false
	}
	cond = c.resolveAliasedCondition(stripSatisfies(cond))
	if prefix, ok := cond.(*parser.PrefixExpression); ok && prefix.Operator == "!" {
		return c.ruledOut(name, t, prefix.Right, !holds)
	}
	if infix, ok := cond.(*parser.InfixExpression); ok && (infix.Operator == "&&" || infix.Operator == "||") {
		// `A && B` holds when A and then B do; it fails when A fails, or
		// when A holds and B fails. `A || B` is the reverse.
		both := infix.Operator == "&&"
		rightRuledOut := func() bool {
			return c.ruledOut(name, c.refineBy(name, t, infix.Left, both), infix.Right, holds)
		}
		if holds == both {
			return c.ruledOut(name, t, infix.Left, holds) || rightRuledOut()
		}
		return c.ruledOut(name, t, infix.Left, holds) && rightRuledOut()
	}
	if id, ok := cond.(*parser.Identifier); ok {
		if id.Value != name {
			return false
		}
		if holds {
			return types.RemoveFalsyTypes(t) == types.Never
		}
		return alwaysTruthy(t)
	}
	// The guard is read with the parameter's declared type, which decides
	// what is a discriminant.
	guard := c.conditionGuard(name, cond)
	if guard == nil || guard.VariableName != name {
		return false
	}
	if guard.IsNegated {
		holds = !holds
	}
	for _, m := range unionMembers(t) {
		if holds && !c.neverSatisfies(m, guard) || !holds && !c.alwaysSatisfies(m, guard) {
			return false
		}
	}
	return true
}

// conditionGuard is the guard a condition without logical operators is on
// the variable name.
func (c *Checker) conditionGuard(name string, cond parser.Expression) *TypeGuard {
	outer := c.env
	defer func() { c.env = outer }()
	c.env = c.envWith(name, c.env.ResolveDeclaredType(name))
	if guard := c.detectTypeGuard(cond); guard != nil {
		return guard
	}
	if !isMemberOrOptionalChaining(cond) {
		return nil
	}
	guard := c.falsyDiscriminantGuard(cond)
	if guard == nil {
		return nil
	}
	// It is the guard of the member being falsy.
	truthy := *guard
	truthy.IsNegated = !guard.IsNegated
	return &truthy
}

// alwaysTruthy reports whether no value of type t is falsy.
func alwaysTruthy(t types.Type) bool {
	for _, m := range unionMembers(t) {
		switch mt := m.(type) {
		case *types.LiteralType:
			if !mt.Value.IsTruthy() {
				return false
			}
		case *types.ObjectType:
			if types.IsEmptyObjectType(mt) {
				return false
			}
		case *types.ArrayType, *types.TupleType:
		default:
			if m != types.Symbol && m != types.NonPrimitive && !isObjectInstance(m) {
				return false
			}
		}
	}
	return true
}

// isObjectInstance reports whether t instantiates a generic interface or
// class, or is a readonly array.
func isObjectInstance(t types.Type) bool {
	if types.IsReadonlyArrayLike(t) {
		return true
	}
	inst, ok := t.(*types.InstantiatedType)
	if !ok || inst.Generic == nil {
		return false
	}
	obj, ok := inst.Substitute().(*types.ObjectType)
	return ok && !types.IsEmptyObjectType(obj)
}

// alwaysSatisfies reports whether guard, taken as not negated, holds for
// every value of the union member m.
func (c *Checker) alwaysSatisfies(m types.Type, guard *TypeGuard) bool {
	if m == types.Any || m == types.Unknown {
		return false
	}
	if guard.DiscriminantProp != "" {
		return !isNullish(m) && !c.discriminantKeeps(m, guard, false)
	}
	want := guard.NarrowedType
	switch {
	case want == nil || want == types.Any || want == types.Symbol:
		// Symbol stands for a unique symbol compared with (literalToType).
		return false
	case guard.Predicate:
		return c.isAssignableWithExpansion(m, want)
	case guard.Instanceof && !isObjectMarker(want):
		return c.isDerivedFrom(m, want)
	case isObjectMarker(want):
		_, isParam := m.(*types.TypeParameterType)
		obj, isObj := m.(*types.ObjectType)
		return !isParam && !(isObj && types.IsEmptyObjectType(obj)) && c.passesObjectGuard(m, guard)
	case isTypeofPrimitive(want):
		return c.allOfTypeof(m, want)
	case isTypeofFunctionMarker(want):
		obj, ok := c.resolveTypeAlias(m).(*types.ObjectType)
		return ok && obj.IsCallable()
	}
	switch w := want.(type) {
	case *types.PropertyExistenceMarker:
		_, optional, exists := c.discriminantProperty(m, w.PropertyName)
		return exists && !optional
	case *types.ArrayType:
		_, isTuple := m.(*types.TupleType)
		_, isArray := m.(*types.ArrayType)
		return isTuple || isArray
	}
	return isUnitType(m) && slices.ContainsFunc(unionMembers(want), func(w types.Type) bool {
		return isUnitType(w) && c.rel.IsIdenticalType(m, w)
	})
}

// neverSatisfies reports whether guard, taken as not negated, holds for no
// value of the union member m.
func (c *Checker) neverSatisfies(m types.Type, guard *TypeGuard) bool {
	if m == types.Any || m == types.Unknown {
		return false
	}
	if guard.DiscriminantProp != "" {
		return !isNullish(m) && !c.discriminantKeeps(m, guard, true)
	}
	want := guard.NarrowedType
	if want == nil || want == types.Any {
		return false
	}
	primitive := isUnitType(m) || isTypeofPrimitive(m)
	if guard.Predicate {
		// Nothing is both: a primitive and a type it is unrelated to, or
		// members of a discriminated union.
		return !slices.ContainsFunc(unionMembers(want), func(w types.Type) bool {
			if c.rel.IsAssignable(w, m) || c.rel.IsAssignable(m, w) {
				return true
			}
			both, isBoth := types.NewIntersectionType(m, w).(*types.IntersectionType)
			return isBoth && !(primitive && (isUnitType(w) || isTypeofPrimitive(w))) && !c.hasConflictingDiscriminant(both)
		})
	}
	if isObjectMarker(want) {
		return primitive && m != types.Null || !guard.Instanceof && c.isFunctionType(m)
	}
	if guard.Instanceof {
		return primitive
	}
	object := !primitive && alwaysTruthy(m)
	if isTypeofFunctionMarker(want) {
		return primitive || object && m != types.NonPrimitive && !c.isFunctionType(m)
	}
	if _, isMarker := want.(*types.PropertyExistenceMarker); isMarker {
		return false
	}
	if _, isArray := want.(*types.ArrayType); isArray {
		return primitive
	}
	if !primitive && !object {
		return false
	}
	// A comparison with a unit type, or typeof naming a primitive.
	return !slices.ContainsFunc(unionMembers(want), func(w types.Type) bool {
		return c.rel.IsAssignable(w, m) || c.rel.IsAssignable(m, w)
	})
}

func (c *Checker) isFunctionType(t types.Type) bool {
	obj, ok := c.resolveTypeAlias(t).(*types.ObjectType)
	return ok && (obj.IsCallable() || obj.IsConstructable() || obj.IsFunctionInterface)
}
