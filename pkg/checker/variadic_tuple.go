package checker

import (
	"slices"

	"github.com/nooga/paserati/pkg/errors"
	"github.com/nooga/paserati/pkg/parser"
	"github.com/nooga/paserati/pkg/types"
)

// variadicTupleType is the type of a tuple with a spread the plain tuple
// type does not express: a generic one, more than one, or one followed by
// other elements. nil when some element does not resolve.
func (c *Checker) variadicTupleType(node *parser.TupleTypeExpression) types.Type {
	elements := make([]types.TupleElement, 0, len(node.Elements))
	for _, e := range node.Elements {
		t := c.resolveTypeAnnotation(e.Type)
		if t == nil {
			return nil
		}
		elements = append(elements, types.TupleElement{Type: t, Optional: e.Optional, Spread: e.Spread})
	}
	if types.TupleUnionSize(elements, c.resolveSpread) >= types.MaxTupleUnion {
		c.addErrorWithCode(node, errors.TS2590, "Expression produces a union type that is too complex to represent.")
	}
	return types.NewVariadicTuple(elements, c.resolveSpread)
}

// resolveSpread evaluates the type a tuple type spreads. It is generic while
// it mentions a type parameter other than as an element of an array or tuple.
func (c *Checker) resolveSpread(t types.Type) (types.Type, bool) {
	for i := 0; i < 8; i++ {
		switch tt := t.(type) {
		case *types.ReadonlyType:
			inner, generic := c.resolveSpread(tt.InnerType)
			if generic {
				return t, true
			}
			return inner, false
		case *types.ArrayType, *types.TupleType, *types.UnionType:
			return t, false
		case *types.TypeParameterType, *types.InferType:
			return t, true
		case *types.GenericTypeAliasForwardReference:
			if c.spreadWaits(tt) {
				return t, true
			}
			inst := c.instantiateAliasReference(tt)
			if inst == nil || inst == t {
				return t, true
			}
			t = inst
		case *types.InstantiatedType:
			sub := tt.Substitute()
			if sub == nil || sub == t {
				return t, true
			}
			t = sub
		case *types.ConditionalType:
			if c.typeContainsTypeParameter(tt.CheckType) || c.typeContainsTypeParameter(tt.ExtendsType) {
				return t, true
			}
			computed := c.computeConditionalType(tt.CheckType, tt.ExtendsType, tt.TrueType, tt.FalseType)
			if computed == nil || computed == t {
				return t, true
			}
			t = computed
		case *types.IndexedAccessType:
			computed := c.computeIndexedAccessType(tt.ObjectType, tt.IndexType)
			if computed == nil || computed == t {
				return t, true
			}
			t = computed
		case *types.MappedType:
			return t, true
		default:
			return t, false
		}
	}
	return t, true
}

// spreadLast is the tuple of elements followed by a spread of rest.
func (c *Checker) spreadLast(elements []types.Type, optional []bool, rest types.Type) types.Type {
	all := make([]types.TupleElement, 0, len(elements)+1)
	for i, t := range elements {
		all = append(all, types.TupleElement{Type: t, Optional: i < len(optional) && optional[i]})
	}
	return types.NewVariadicTuple(append(all, types.TupleElement{Type: rest, Spread: true}), c.resolveSpread)
}

// spreadWaits reports whether a spread alias reference waits for its
// arguments: one still naming a type parameter or an `infer X` is expanded
// only when the alias is itself an array or tuple. Expanding a conditional
// alias would mix its own `infer X` with the one in the argument.
func (c *Checker) spreadWaits(ref *types.GenericTypeAliasForwardReference) bool {
	open := false
	for _, arg := range ref.TypeArguments {
		var inferred []string
		collectInferTypeNames(arg, &inferred, map[types.Type]bool{})
		if len(inferred) > 0 || arg != nil && c.typeContainsTypeParameter(arg) {
			open = true
			break
		}
	}
	if !open {
		return false
	}
	resolved, found := c.env.ResolveType(ref.AliasName)
	if ref.Scope != nil {
		if t, ok := ref.Scope(ref.AliasName); ok {
			resolved, found = t, true
		}
	}
	generic, ok := resolved.(*types.GenericType)
	if !found || !ok {
		return true
	}
	body := generic.Body
	if ro, isRO := body.(*types.ReadonlyType); isRO {
		body = ro.InnerType
	}
	switch body.(type) {
	case *types.ArrayType, *types.TupleType:
		return false
	}
	return true
}

// variadicPairs pairs the elements of a tuple target with one generic
// spread, [A, ...T, B], with those of source: the spread takes, as a tuple,
// what the elements around it leave (tsc's inferFromObjectTypes). Of two
// spreads in a row, [...T, ...U], the first takes as many as arguments were
// given for it. nil when the target has no or other spreads, or source is too
// short or open.
func (c *Checker) variadicPairs(target, source *types.TupleType) [][2]types.Type {
	spread := slices.IndexFunc(target.Variadic, func(e types.TupleElement) bool { return e.Spread })
	if spread < 0 || source.Variadic != nil || len(source.Trailing) > 0 {
		return nil
	}
	split := -1 // elements of the first of two spreads
	last := spread
	if last+1 < len(target.Variadic) && target.Variadic[last+1].Spread {
		first, ok := target.Variadic[spread].Type.(*types.TypeParameterType)
		if !ok {
			return nil
		}
		arity, known := c.restArity[first.Parameter]
		if !known && spread == 0 && last == len(target.Variadic)-2 && len(source.ElementTypes) == 0 && source.RestElementType != nil {
			// Each may take any part of an array.
			return [][2]types.Type{{first, source.RestElementType}, {target.Variadic[1].Type, source.RestElementType}}
		}
		if !known {
			return nil
		}
		split = arity
		last++
	}
	if slices.ContainsFunc(target.Variadic[last+1:], func(e types.TupleElement) bool { return e.Spread }) {
		return nil
	}
	after := len(target.Variadic) - last - 1
	if len(source.ElementTypes) < spread+after || after > 0 && source.RestElementType != nil {
		return nil
	}
	end := len(source.ElementTypes) - after
	slice := func(from, to int, rest types.Type) types.Type {
		part := &types.TupleType{ElementTypes: source.ElementTypes[from:to:to], RestElementType: rest}
		if len(source.OptionalElements) >= to {
			part.OptionalElements = source.OptionalElements[from:to:to]
		}
		return part
	}
	var pairs [][2]types.Type
	for i, e := range target.Variadic[:spread] {
		pairs = append(pairs, [2]types.Type{e.Type, source.ElementTypes[i]})
	}
	if split >= 0 {
		// Arguments past the fixed elements come from the rest element.
		at := min(spread+split, end)
		first := slice(spread, at, nil).(*types.TupleType)
		if missing := spread + split - at; missing > 0 {
			rest, ok := source.RestElementType.(*types.ArrayType)
			if !ok {
				return nil
			}
			first.ElementTypes = append(first.ElementTypes, slices.Repeat([]types.Type{rest.ElementType}, missing)...)
			first.OptionalElements = nil
		}
		pairs = append(pairs, [2]types.Type{target.Variadic[spread].Type, first}, [2]types.Type{target.Variadic[last].Type, slice(at, end, source.RestElementType)})
	} else {
		pairs = append(pairs, [2]types.Type{target.Variadic[spread].Type, slice(spread, end, source.RestElementType)})
	}
	for i, e := range target.Variadic[last+1:] {
		pairs = append(pairs, [2]types.Type{e.Type, source.ElementTypes[end+i]})
	}
	return pairs
}

// noteRestArity notes how many arguments a call gives for a rest parameter
// typed by a type parameter of sig, until the function returned is called.
func (c *Checker) noteRestArity(sig *types.Signature, argTypes []types.Type) func() {
	rest, ok := sig.RestParameterType.(*types.TypeParameterType)
	if !ok {
		return func() {}
	}
	for i := len(sig.ParameterTypes); i < len(argTypes); i++ {
		if c.inferSpreadArgs[i] {
			return func() {}
		}
	}
	arity := max(len(argTypes)-len(sig.ParameterTypes), 0)
	saved := c.restArity
	c.restArity = map[*types.TypeParameter]int{rest.Parameter: arity}
	return func() { c.restArity = saved }
}

// restConstraints infers from the parameters of arg that param takes with its
// rest parameter: `(...a: A) => R` against `(x: number, y: string) => R`, or
// `(...a: [...A, ...B]) => R`.
func (c *Checker) restConstraints(param, arg *types.Signature, seen map[constraintTypePair]bool) []TypeParameterConstraint {
	left := func() types.Type {
		expanded := withTupleRestExpanded(c.baseSignature(arg))
		return restTypeAt(expanded, min(len(param.ParameterTypes), len(expanded.ParameterTypes)))
	}
	var constraints []TypeParameterConstraint
	switch rest := param.RestParameterType.(type) {
	case *types.TypeParameterType:
		t := left()
		if sameTypeParameter(t, rest) {
			return nil
		}
		constraints = c.collectConstraintsFromTypeSeen(rest, t, seen)
	case *types.TupleType:
		if rest.Variadic == nil {
			return nil
		}
		t := left()
		if _, isArray := t.(*types.ArrayType); isArray {
			t = &types.TupleType{RestElementType: t}
		}
		constraints = c.collectConstraintsFromTypeSeen(rest, t, seen)
	}
	for i := range constraints {
		constraints[i].Rest = true
	}
	return constraints
}

// preferRestCandidates replaces the candidate of a type parameter with the
// parameters of a callback where the callback does not take the former: of
// `call<A extends any[]>(f: (...a: A) => void, ...a: A)`, A is what f takes
// unless the arguments suit it (tsc's getInferredType prefers a covariant
// candidate only then).
func (c *Checker) preferRestCandidates(constraints []TypeParameterConstraint, best map[*types.TypeParameter][]types.Type) {
	for _, con := range constraints {
		if !con.Rest {
			continue
		}
		cur := best[con.TypeParameter]
		if len(cur) != 1 || cur[0] == con.InferredType || types.ElementOf(cur[0]) == nil {
			continue
		}
		if !c.rel.IsAssignable(cur[0], con.InferredType) {
			best[con.TypeParameter] = []types.Type{con.InferredType}
		}
	}
}

// isRestCandidate reports whether constraints has a callback's parameters as a
// candidate for tp.
func isRestCandidate(constraints []TypeParameterConstraint, tp *types.TypeParameter) bool {
	return slices.ContainsFunc(constraints, func(con TypeParameterConstraint) bool { return con.Rest && con.TypeParameter == tp })
}
