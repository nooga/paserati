package checker

import (
	"slices"

	"github.com/nooga/paserati/pkg/parser"
	"github.com/nooga/paserati/pkg/types"
)

// returnContextInferences are the type arguments the type a generic call is
// expected to have implies, by name: T = "a" | "b" for `box("a")` as a
// Box<"a" | "b"> with box<T>(x: T): Box<T> (tsc's returnMapper). They only
// type the arguments contextually.
func (c *Checker) returnContextInferences(callNode *parser.CallExpression, genericSig *types.Signature) map[string]types.Type {
	return c.contextInferences(c.returnContexts[callNode], genericSig)
}

// contextInferences are the type arguments of genericSig its result being
// expected implies, by name.
func (c *Checker) contextInferences(expected types.Type, genericSig *types.Signature) map[string]types.Type {
	if expected == nil || expected == types.Any || genericSig.ReturnType == nil {
		return nil
	}
	if _, isUnion := expected.(*types.UnionType); isUnion {
		if rest := types.RemoveNullUndefined(expected); rest != types.Never {
			expected = rest
		}
	}
	var inferred map[string]types.Type
	for tp, t := range c.inferFromReturnType(genericSig, expected) {
		if t == nil || t == types.Any || t == types.Unknown || !containsTypeParameter(genericSig.TypeParameters, tp) {
			continue
		}
		if inferred == nil {
			inferred = map[string]types.Type{}
		}
		inferred[tp.Name] = t
	}
	return inferred
}

// inferFromReturnType infers the type parameters of sig from expected, the
// type its result is to have. The literal types of expected are declared
// ones, which do not widen.
func (c *Checker) inferFromReturnType(sig *types.Signature, expected types.Type) map[*types.TypeParameter]types.Type {
	saved := c.inferringReturn
	c.inferringReturn = true
	defer func() { c.inferringReturn = saved }()
	retSig := &types.Signature{ParameterTypes: []types.Type{sig.ReturnType}}
	if generic := soleGenericSignature(expected); generic != nil {
		// `const f: <A>(a: A[]) => A[][] = arrayMap(x => [x])`: what is
		// inferred may be that A (tsc instantiates the signature with its own
		// type parameters).
		own := *generic
		own.TypeParameters = nil
		expected = types.NewFunctionType(&own)
	}
	constraints := c.collectTypeParameterConstraints(retSig, []types.Type{stripReadonlyArrays(expected)})
	// What an enclosing call is yet to infer says nothing about this one:
	// the TResult1 of `p.then(() => new Promise(r => r(1)))`.
	constraints = slices.DeleteFunc(constraints, func(tc TypeParameterConstraint) bool { return c.mentionsInferring(tc.InferredType) })
	return c.solveTypeParameterConstraints(constraints)
}

// mentionsInferring reports whether t refers to a type parameter of a call
// whose arguments are being checked to infer it.
func (c *Checker) mentionsInferring(t types.Type) bool {
	if len(c.inferringParams) == 0 || t == nil {
		return false
	}
	open := make(map[*types.TypeParameter]types.Type, len(c.inferringParams))
	for _, tp := range c.inferringParams {
		if !c.isTypeParameterInScope(tp) { // (a function calling itself)
			open[tp] = nil
		}
	}
	return len(open) > 0 && types.MentionsAnyTypeParameter(t, open)
}

func containsTypeParameter(list []*types.TypeParameter, tp *types.TypeParameter) bool {
	for _, p := range list {
		if p == tp {
			return true
		}
	}
	return false
}

// admitsBoolean reports whether t is, or is a union with, boolean.
func admitsBoolean(t types.Type) bool {
	for _, m := range unionMembers(t) {
		if m == types.Boolean {
			return true
		}
	}
	return false
}

// iterableElementContext is the type t gives the elements of an array literal
// when t is an Iterable or ArrayLike, or a union of them with arrays and
// types no array is of (getContextualTypeForElementExpression); nil otherwise.
func iterableElementContext(t types.Type) types.Type {
	var elements []types.Type
	iterable := false
	for _, m := range unionMembers(t) {
		m = types.Unwrap(m)
		if ro, ok := m.(*types.ReadonlyType); ok {
			m = ro.InnerType
		}
		switch mt := m.(type) {
		case *types.ArrayType:
			elements = append(elements, mt.ElementType)
		case *types.InstantiatedType:
			if mt.Generic == nil || !takesArrays(mt.Generic.Name) || len(mt.TypeArguments) == 0 {
				return nil
			}
			elements, iterable = append(elements, mt.TypeArguments[0]), true
		case *types.ObjectType:
			if !takesArrays(mt.GenericName) || len(mt.GenericArgs) == 0 {
				return nil
			}
			elements, iterable = append(elements, mt.GenericArgs[0]), true
		case *types.Primitive, *types.LiteralType:
		default:
			return nil
		}
	}
	if !iterable {
		return nil
	}
	return types.NewUnionType(elements...)
}

func takesArrays(generic string) bool {
	return generic == "Iterable" || generic == "ArrayLike" || generic == "ConcatArray"
}

// widenKept widens t, except a literal marked as not widening.
func (c *Checker) widenKept(t types.Type) types.Type {
	if lit, ok := t.(*types.LiteralType); ok && lit.Regular {
		return t
	}
	return c.rel.DeeplyWidenType(t)
}

// takesReturnContext reports whether what arg is depends on its contextual
// type: a literal, or an expression that may be one.
func takesReturnContext(arg parser.Expression) bool {
	switch e := arg.(type) {
	case *parser.ArrayLiteral, *parser.ObjectLiteral, *parser.TernaryExpression, *parser.CallExpression, *parser.NewExpression, *parser.AwaitExpression:
		return true
	case *parser.InfixExpression:
		return e.Operator == "||" || e.Operator == "??" || e.Operator == "&&"
	}
	if _, ok := arg.(*parser.OptionalCallExpression); ok {
		return true
	}
	return chainedCall(arg) != nil || isLiteralNode(arg)
}

// keepContextLiterals is t, the type of an argument checked with the
// contextual type context, with the literals that context asks for marked as
// not widening (getWidenedLiteralLikeTypeForContextualType).
func (c *Checker) keepContextLiterals(t, context types.Type, depth int) types.Type {
	if context == nil || depth > 6 {
		return t
	}
	switch tt := t.(type) {
	case *types.LiteralType:
		// (boolean is left out of the context: box(false) as a Box<boolean>
		// is not a Box<false>.)
		if !tt.Regular && !admitsBoolean(context) && admitsLiteral(context, tt, 0) {
			return &types.LiteralType{Value: tt.Value, Regular: true}
		}
	case *types.UnionType:
		members := make([]types.Type, len(tt.Types))
		changed := false
		for i, m := range tt.Types {
			members[i] = c.keepContextLiterals(m, context, depth+1)
			changed = changed || members[i] != m
		}
		if changed {
			return types.NewUnionType(members...)
		}
	case *types.TupleType:
		// (A literal in an array literal with a tuple for context.)
		if !isArrayContext(context) {
			return t
		}
		var kept []types.Type
		for i, el := range tt.ElementTypes {
			if with := c.keepContextLiterals(el, elementContext(context, i), depth+1); with != el {
				if kept == nil {
					kept = slices.Clone(tt.ElementTypes)
				}
				kept[i] = with
			}
		}
		if kept != nil {
			out := *tt
			out.ElementTypes = kept
			return &out
		}
	case *types.ObjectType:
		if !tt.ObjectLiteral && !tt.SpreadLiteral {
			return t
		}
		var kept map[string]types.Type
		for _, name := range tt.PropertyNames() {
			prop := tt.Props()[name]
			if with := c.keepContextLiterals(prop, c.contextualMember(context, name), depth+1); with != prop {
				if kept == nil {
					kept = map[string]types.Type{}
				}
				kept[name] = with
			}
		}
		for name, prop := range kept {
			tt.Properties[name] = prop
		}
	}
	return t
}

// asyncReturnContext is the contextual type of value, returned by an async
// function whose return type is rt: the awaited type, or a promise of it
// where value can be one.
func (c *Checker) asyncReturnContext(value parser.Expression, rt types.Type) types.Type {
	awaited := c.getAwaitedType(rt)
	isCall := false
	switch value.(type) {
	case *parser.NewExpression:
		if awaited == types.Void {
			return voidOrPromise()
		}
		isCall = true
	case *parser.CallExpression:
		isCall = true
	}
	if !isCall || awaited == nil || awaited == types.Any || awaited == types.Unknown || awaited == types.Void {
		return awaited
	}
	return types.NewUnionType(awaited, types.NewInstantiatedType(types.PromiseLikeGeneric, []types.Type{awaited}))
}

// voidPromiseContext reports whether the contextual return type rt of an async
// function is void or a promise of it. What the function returns is not
// checked against it, but it says what `return new Promise(...)` makes.
func (c *Checker) voidPromiseContext(rt types.Type) bool {
	return rt != nil && c.getAwaitedType(rt) == types.Void
}

// returnsVoidPromise reports whether value, returned by the function being
// checked, is a `new` expression voidPromiseContext types.
func (c *Checker) returnsVoidPromise(value parser.Expression) bool {
	_, isNew := value.(*parser.NewExpression)
	return isNew && c.voidPromiseBody
}

// voidOrPromise is void | PromiseLike<void>.
func voidOrPromise() types.Type {
	return types.NewUnionType(types.Void, types.NewInstantiatedType(types.PromiseLikeGeneric, []types.Type{types.Void}))
}

// returnedPart is the part of context, a union such as U | readonly U[] with
// a guessed U, that a function returning t returns: the members some member of
// t fits. U is then inferred from it as it would be from t, and not from the
// guess for the others. Any other context is returned as it is.
func (c *Checker) returnedPart(context, t types.Type) types.Type {
	u, ok := context.(*types.UnionType)
	if !ok || !slices.ContainsFunc(u.Types, isReadonlyArray) {
		return context
	}
	isEmpty := func(t types.Type) bool { // it fits any array
		arr, ok := t.(*types.ArrayType)
		return ok && arr.ElementType == types.Never
	}
	from := slices.DeleteFunc(slices.Clone(unionMembers(t)), isEmpty)
	part := slices.DeleteFunc(slices.Clone(u.Types), func(m types.Type) bool {
		return !slices.ContainsFunc(from, func(t types.Type) bool { return c.rel.IsAssignable(t, m) })
	})
	if len(part) == 0 {
		return context
	}
	return types.NewUnionType(part...)
}

func isReadonlyArray(t types.Type) bool {
	ro, ok := t.(*types.ReadonlyType)
	if !ok {
		return false
	}
	_, ok = ro.InnerType.(*types.ArrayType)
	return ok
}

// inferFromArrow marks arrow as an argument type parameters are inferred
// from until the function returned is called: what it returns is not checked
// against a contextual type that names them still, nor, with
// fromReturnContext, against one guessed from the type of the call's result.
func (c *Checker) inferFromArrow(arrow *parser.ArrowFunctionLiteral, fromReturnContext bool) (done func()) {
	if c.inferenceArrows == nil {
		c.inferenceArrows = map[*parser.ArrowFunctionLiteral]bool{}
	}
	c.inferenceArrows[arrow] = true
	unchecked := fromReturnContext && !c.uncheckedArrows[arrow]
	if unchecked {
		if c.uncheckedArrows == nil {
			c.uncheckedArrows = map[*parser.ArrowFunctionLiteral]bool{}
		}
		c.uncheckedArrows[arrow] = true
	}
	if fromReturnContext {
		if c.returnContextArrows == nil {
			c.returnContextArrows = map[*parser.ArrowFunctionLiteral]bool{}
		}
		c.returnContextArrows[arrow] = true
	}
	return func() {
		delete(c.inferenceArrows, arrow)
		delete(c.returnContextArrows, arrow)
		if unchecked {
			delete(c.uncheckedArrows, arrow)
		}
	}
}

// hintsTuple reports whether t is a union with a tuple type, as the
// constraint of `T extends readonly unknown[] | []` is: an array literal for
// T is then a tuple.
func hintsTuple(t types.Type) bool {
	u, ok := t.(*types.UnionType)
	if !ok {
		return false
	}
	for _, m := range u.Types {
		if ro, ok := m.(*types.ReadonlyType); ok {
			m = ro.InnerType
		}
		if _, ok := m.(*types.TupleType); ok {
			return true
		}
	}
	return false
}

// checkTupleHintedLiteral types lit as the tuple of its elements.
func (c *Checker) checkTupleHintedLiteral(lit *parser.ArrayLiteral) {
	c.checkArrayLiteral(lit)
	if tuple := c.elementTuple(lit); tuple != nil {
		lit.SetComputedType(tuple)
	}
}

// elementTuple is the tuple of the elements of lit, checked already, or nil
// if they are not known one by one.
func (c *Checker) elementTuple(lit *parser.ArrayLiteral) types.Type {
	elems := make([]types.Type, len(lit.Elements))
	for i, e := range lit.Elements {
		if isNilNode(e) {
			return nil
		}
		if _, spread := e.(*parser.SpreadElement); spread {
			return nil
		}
		t := e.GetComputedType()
		if t == nil {
			return nil
		}
		elems[i] = c.widenElement(e, t)
	}
	return &types.TupleType{ElementTypes: elems}
}
