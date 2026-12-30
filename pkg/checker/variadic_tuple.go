package checker

import (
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
// what the elements around it leave (tsc's inferFromObjectTypes). nil when
// the target has no or several spreads, or source is too short or open.
func variadicPairs(target, source *types.TupleType) [][2]types.Type {
	spread := -1
	for i, e := range target.Variadic {
		if !e.Spread {
			continue
		}
		if spread >= 0 {
			return nil
		}
		spread = i
	}
	after := len(target.Variadic) - spread - 1
	if spread < 0 || source.Variadic != nil || len(source.Trailing) > 0 ||
		len(source.ElementTypes) < spread+after || after > 0 && source.RestElementType != nil {
		return nil
	}
	var pairs [][2]types.Type
	for i, e := range target.Variadic[:spread] {
		pairs = append(pairs, [2]types.Type{e.Type, source.ElementTypes[i]})
	}
	end := len(source.ElementTypes) - after
	middle := &types.TupleType{ElementTypes: source.ElementTypes[spread:end:end], RestElementType: source.RestElementType}
	if len(source.OptionalElements) >= end {
		middle.OptionalElements = source.OptionalElements[spread:end:end]
	}
	pairs = append(pairs, [2]types.Type{target.Variadic[spread].Type, middle})
	for i, e := range target.Variadic[spread+1:] {
		pairs = append(pairs, [2]types.Type{e.Type, source.ElementTypes[end+i]})
	}
	return pairs
}
