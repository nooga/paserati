package checker

import (
	"github.com/nooga/paserati/pkg/parser"
	"github.com/nooga/paserati/pkg/types"
)

// intersectedFunctionContext is the expected type t of a function with each
// intersection of functions in it as the one function whose signature types
// the parameters, tsc's getIntersectedSignatures: `v => 1` against
// `((v: number) => T) & ((v: string) => U)` has a `v: number | string`.
func (c *Checker) intersectedFunctionContext(t types.Type) types.Type {
	switch tt := t.(type) {
	case *types.IntersectionType:
		spread := distributeIntersectionMembers(&types.UnionType{Types: []types.Type{tt}})
		if len(spread.Types) == 1 {
			if fn := c.intersectedFunction(tt); fn != nil {
				return fn
			}
			return t
		}
		return c.intersectedFunctionContext(spread)
	case *types.UnionType:
		var members []types.Type
		for i, m := range tt.Types {
			inter, ok := m.(*types.IntersectionType)
			if !ok {
				continue
			}
			var with types.Type
			switch {
			case isNeverIntersection(inter):
				with = types.Never
			default:
				if fn := c.intersectedFunction(inter); fn != nil {
					with = fn
				}
			}
			if with == nil {
				continue
			}
			if members == nil {
				members = append(members, tt.Types...)
			}
			members[i] = with
		}
		if members != nil {
			return types.NewUnionType(members...)
		}
	}
	return t
}

// isNeverIntersection reports whether one member of inter is null or
// undefined and another a different one or an object.
func isNeverIntersection(inter *types.IntersectionType) bool {
	nullish, others := map[types.Type]bool{}, false
	for _, m := range inter.Types {
		switch m := m.(type) {
		case *types.Primitive:
			if m == types.Null || m == types.Undefined {
				nullish[m] = true
			}
		case *types.ObjectType, *types.ArrayType, *types.TupleType:
			others = true
		}
	}
	return len(nullish) > 1 || len(nullish) == 1 && others
}

// intersectedFunction is a function with the signatures of inter's members
// combined, nil unless each member is a function with a single one, none of
// them generic.
func (c *Checker) intersectedFunction(inter *types.IntersectionType) types.Type {
	var one *types.Signature
	for _, m := range inter.Types {
		fn, ok := m.(*types.ObjectType)
		if !ok || len(fn.CallSigs()) != 1 {
			return nil
		}
		sig := fn.CallSigs()[0]
		if len(sig.TypeParameters) > 0 || sig.ThisType != nil {
			return nil
		}
		if sig.RestParameterType != nil {
			if _, isArr := sig.RestParameterType.(*types.ArrayType); !isArr {
				return nil
			}
		}
		if one == nil {
			one = sig
			continue
		}
		both := c.combineSignatures(one, sig, func(a, b types.Type) types.Type { return types.NewUnionType(a, b) })
		both.ReturnType = nil
		if one.ReturnType != nil && sig.ReturnType != nil {
			both.ReturnType = types.NewIntersectionType(one.ReturnType, sig.ReturnType)
		}
		one = both
	}
	return types.NewFunctionType(one)
}

// indexedMemberContext is the contextual type an index signature of expected
// gives the object literal member with the given key, nil when it has none.
func indexedMemberContext(expected *types.ObjectType, key parser.Expression) types.Type {
	numeric := false
	switch k := key.(type) {
	case *parser.Identifier, *parser.ComputedPropertyName:
	case *parser.StringLiteral:
		numeric = isNumericPropertyName(k.Value)
	case *parser.NumberLiteral:
		numeric = true
	default:
		return nil
	}
	var t types.Type
	for _, sig := range expected.IndexSigs() {
		switch {
		case sig == nil || sig.IsMapped || sig.Synthetic:
		case sig.KeyType == types.Number && numeric:
			return sig.ValueType
		case sig.KeyType == types.String:
			t = sig.ValueType
		}
	}
	return t
}
