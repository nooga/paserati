package checker

import (
	"fmt"
	"slices"

	"github.com/nooga/paserati/pkg/types"
)

// unionSignatures is tsc's getUnionSignatures for the call (or construct)
// signatures of a union's members, restricted to signatures without `this`
// parameters and with plain array rest parameters. A generic signature of the
// first member is kept only if every other has an identical one. Of the
// others, a signature
// is kept when every member has one matching it (the same parameters, or as a
// fallback one needing no more arguments whose parameters accept its own); it
// then returns the union of the matches' return types. When nothing matches
// and at most one member is overloaded, each of that member's signatures is
// combined with the other members' first signature. ok is false when the
// members are not all like that, and the caller keeps its own handling.
func (c *Checker) unionSignatures(u *types.UnionType, construct bool) (sigs []*types.Signature, ok bool) {
	var lists [][]*types.Signature
	overloaded := -2 // -2: none, -1: several members, else that member's index
	for i, m := range u.Types {
		obj, isObj := m.(*types.ObjectType)
		if !isObj {
			return nil, false
		}
		list := obj.CallSigs()
		if construct {
			list = obj.ConstructSigs()
		}
		if len(list) == 0 {
			return nil, false
		}
		for _, s := range list {
			if s.ThisType != nil {
				return nil, false
			}
			if s.RestParameterType != nil {
				if _, isArr := s.RestParameterType.(*types.ArrayType); !isArr {
					return nil, false
				}
			}
		}
		if len(list) > 1 {
			if overloaded == -2 {
				overloaded = i
			} else {
				overloaded = -1
			}
		}
		lists = append(lists, list)
	}
	if len(lists) < 2 {
		return nil, false
	}

	for i, l := range lists {
		for _, s := range l {
			if len(s.TypeParameters) > 0 {
				if i == 0 && c.inEveryList(lists[1:], s) {
					sigs = append(sigs, s)
				}
				continue
			}
			if c.findMatchingUnionSignature(sigs, s, false) != nil {
				continue
			}
			var matches []*types.Signature
			for j, other := range lists {
				var match *types.Signature
				if j == i {
					match = s
				} else if match = c.findMatchingUnionSignature(other, s, false); match == nil {
					match = c.findMatchingUnionSignature(other, s, true)
				}
				if match == nil {
					matches = nil
					break
				}
				if !containsSignature(matches, match) {
					matches = append(matches, match)
				}
			}
			if matches == nil {
				continue
			}
			combined := *s
			if len(matches) > 1 {
				returns := make([]types.Type, len(matches))
				for k, m := range matches {
					returns[k] = m.ReturnType
				}
				combined.ReturnType = types.NewUnionType(returns...)
			}
			sigs = append(sigs, &combined)
		}
	}
	if len(sigs) > 0 || overloaded == -1 {
		return sigs, true
	}

	master := 0
	if overloaded >= 0 {
		master = overloaded
	}
	for _, s := range lists[master] {
		acc := s
		for j, l := range lists {
			if j == master {
				continue
			}
			other := l[0]
			if len(acc.TypeParameters) > 0 && len(other.TypeParameters) > 0 {
				if other = c.withTypeParametersOf(other, acc); other == nil {
					return nil, true
				}
			}
			generic := acc
			if len(generic.TypeParameters) == 0 {
				generic = other
			}
			acc = c.combineUnionSignatures(acc, other)
			acc.TypeParameters, acc.OuterSubstitution = generic.TypeParameters, generic.OuterSubstitution
		}
		sigs = append(sigs, acc)
	}
	return sigs, true
}

func containsSignature(list []*types.Signature, s *types.Signature) bool {
	for _, o := range list {
		if o == s {
			return true
		}
	}
	return false
}

// paramCount is tsc's getParameterCount: the parameters, a rest counting once.
func paramCount(s *types.Signature) int {
	if s.RestParameterType != nil {
		return len(s.ParameterTypes) + 1
	}
	return len(s.ParameterTypes)
}

// typeAtPosition is tsc's tryGetTypeAtPosition: the type an argument at
// position i is checked against, nil past the parameters.
func typeAtPosition(s *types.Signature, i int) types.Type {
	if i < len(s.ParameterTypes) {
		return s.ParameterTypes[i]
	}
	if arr, ok := s.RestParameterType.(*types.ArrayType); ok {
		return arr.ElementType
	}
	return nil
}

// findMatchingUnionSignature is tsc's findMatchingSignature ignoring return
// types: a signature of list with s's parameter counts and identical
// parameter types, or with partial, one needing no more arguments than s
// whose parameters accept s's.
func (c *Checker) findMatchingUnionSignature(list []*types.Signature, s *types.Signature, partial bool) *types.Signature {
	for _, o := range list {
		if o == s {
			return o
		}
		if len(o.TypeParameters) != len(s.TypeParameters) {
			continue
		}
		exact := paramCount(o) == paramCount(s) && requiredParamCount(o) == requiredParamCount(s) &&
			(o.RestParameterType != nil) == (s.RestParameterType != nil)
		if !exact && !(partial && requiredParamCount(o) <= requiredParamCount(s)) {
			continue
		}
		related := true
		for i := 0; i < paramCount(s) && related; i++ {
			ot, st := typeAtPosition(o, i), typeAtPosition(s, i)
			if ot == nil {
				ot = types.Any
			}
			if partial {
				related = c.rel.IsAssignable(st, ot)
			} else {
				related = c.rel.IsAssignable(st, ot) && c.rel.IsAssignable(ot, st)
			}
		}
		if related {
			return o
		}
	}
	return nil
}

// combineUnionSignatures is tsc's combineSignaturesOfUnionMembers: each
// parameter is the intersection of both signatures' parameters at its
// position (unknown where one has none), the argument count needed is the
// larger, a rest parameter survives, and the return types unite.
func (c *Checker) combineUnionSignatures(left, right *types.Signature) *types.Signature {
	combined := c.combineSignatures(left, right, func(a, b types.Type) types.Type {
		return c.intersectParameterTypes([]types.Type{a, b})
	})
	combined.ReturnType = types.NewUnionType(left.ReturnType, right.ReturnType)
	return combined
}

// combineSignatures is a signature taking the arguments of left and right,
// with each parameter theirs joined.
func (c *Checker) combineSignatures(left, right *types.Signature, join func(a, b types.Type) types.Type) *types.Signature {
	longest, shorter := left, right
	if paramCount(right) > paramCount(left) {
		longest, shorter = right, left
	}
	count := paramCount(longest)
	eitherRest := left.RestParameterType != nil || right.RestParameterType != nil
	extraRest := eitherRest && longest.RestParameterType == nil
	minLongest, minShorter := requiredParamCount(longest), requiredParamCount(shorter)
	required := minLongest
	if minShorter > required {
		required = minShorter
	}
	combined := &types.Signature{}
	for i := 0; i < count; i++ {
		lt := typeAtPosition(longest, i)
		st := typeAtPosition(shorter, i)
		t := lt
		if st != nil {
			t = join(lt, st)
		}
		name := paramNameAt(left, i)
		if rn := paramNameAt(right, i); name == "" || (rn != "" && rn != name) {
			if name == "" {
				name = rn
			} else {
				name = fmt.Sprintf("arg%d", i)
			}
		}
		if eitherRest && !extraRest && i == count-1 {
			combined.RestParameterType = &types.ArrayType{ElementType: t}
			combined.IsVariadic = true
			continue
		}
		combined.ParameterTypes = append(combined.ParameterTypes, t)
		combined.ParameterNames = append(combined.ParameterNames, name)
		combined.OptionalParams = append(combined.OptionalParams, i >= required)
	}
	if extraRest {
		t := typeAtPosition(shorter, count)
		if t == nil {
			t = types.Any
		}
		combined.RestParameterType = &types.ArrayType{ElementType: t}
		combined.IsVariadic = true
	}
	return combined
}

func paramNameAt(s *types.Signature, i int) string {
	if i < len(s.ParameterNames) {
		return s.ParameterNames[i]
	}
	return ""
}

// intersectParameterTypes is the intersection of parameter types, never for
// disjoint primitives (number & string).
func (c *Checker) intersectParameterTypes(parts []types.Type) types.Type {
	acc := parts[0]
	for _, p := range parts[1:] {
		switch {
		case c.rel.IsAssignable(acc, p):
		case c.rel.IsAssignable(p, acc):
			acc = p
		case isPrimitiveLike(acc) && isPrimitiveLike(p):
			return types.Never
		default:
			acc = types.NewIntersectionType(acc, p)
		}
	}
	return acc
}

func isPrimitiveLike(t types.Type) bool {
	switch t {
	case types.Number, types.String, types.Boolean, types.BigInt, types.Symbol, types.Null, types.Undefined:
		return true
	}
	_, lit := t.(*types.LiteralType)
	return lit
}

// requiredParamCount is the number of leading non-optional parameters.
func requiredParamCount(s *types.Signature) int {
	n := 0
	for i := range s.ParameterTypes {
		if i < len(s.OptionalParams) && s.OptionalParams[i] {
			break
		}
		n++
	}
	return n
}

// inEveryList reports whether each list has a signature identical to the
// generic s, up to the names of the type parameters.
func (c *Checker) inEveryList(lists [][]*types.Signature, s *types.Signature) bool {
	for _, list := range lists {
		if !slices.ContainsFunc(list, func(o *types.Signature) bool {
			o = c.withTypeParametersOf(o, s)
			return o != nil && c.findMatchingUnionSignature([]*types.Signature{o}, s, false) != nil &&
				c.rel.IsAssignable(o.ReturnType, s.ReturnType) && c.rel.IsAssignable(s.ReturnType, o.ReturnType)
		}) {
			return false
		}
	}
	return true
}

// withTypeParametersOf is the generic signature o in terms of s's type
// parameters, or nil if they do not have the same ones (tsc's
// compareTypeParametersIdentical).
func (c *Checker) withTypeParametersOf(o, s *types.Signature) *types.Signature {
	if len(o.TypeParameters) != len(s.TypeParameters) {
		return nil
	}
	renamed := make(map[*types.TypeParameter]types.Type, len(o.TypeParameters))
	for i, p := range o.TypeParameters {
		renamed[p] = &types.TypeParameterType{Parameter: s.TypeParameters[i]}
	}
	have := c.substituteTypeParameters(c.constraintsOf(o), renamed).ParameterTypes
	for i, want := range c.constraintsOf(s).ParameterTypes {
		if t := have[i]; t != want && !(c.rel.IsAssignable(t, want) && c.rel.IsAssignable(want, t)) {
			return nil
		}
	}
	renamedSig := c.substituteTypeParameters(o, renamed)
	renamedSig.TypeParameters = s.TypeParameters
	return renamedSig
}

// constraintsOf is a signature taking the constraints of the generic sig's
// type parameters, unknown for one without.
func (c *Checker) constraintsOf(sig *types.Signature) *types.Signature {
	constraints := &types.Signature{TypeParameters: sig.TypeParameters}
	c.withCallOuterSubstitution(sig, func() {
		for _, p := range sig.TypeParameters {
			t := types.Type(types.Unknown)
			if p.Constraint != nil && p.Constraint != types.Any {
				t = c.constraintOf(p)
			}
			constraints.ParameterTypes = append(constraints.ParameterTypes, t)
		}
	})
	return constraints
}

// genericMethodCallable is the callable a generic method (g, whose body is
// body) is called as: its type parameters, and their defaults, go with its
// signatures (`then<TResult1 = T, TResult2 = never>(...)`).
func genericMethodCallable(g *types.GenericType, body *types.ObjectType) *types.ObjectType {
	sigs := body.CallSigs()
	if len(sigs) == 0 || len(g.TypeParameters) == 0 {
		return body
	}
	withParams := make([]*types.Signature, len(sigs))
	changed := false
	for i, sig := range sigs {
		withParams[i] = sig
		if len(sig.TypeParameters) == 0 {
			cp := *sig
			cp.TypeParameters = g.TypeParameters
			withParams[i] = &cp
			changed = true
		}
	}
	if !changed {
		return body
	}
	callable := types.NewObjectType()
	callable.Materialize()
	callable.CallSignatures = withParams
	return callable
}

// genericMethodsCallable is u with its generic methods as the callables they
// are called as.
func genericMethodsCallable(u *types.UnionType) types.Type {
	var members []types.Type
	for i, m := range u.Types {
		g, ok := m.(*types.GenericType)
		if !ok {
			continue
		}
		if body, ok := g.Body.(*types.ObjectType); ok && body.IsCallable() {
			if members == nil {
				members = append(members, u.Types...)
			}
			members[i] = genericMethodCallable(g, body)
		}
	}
	if members == nil {
		return u
	}
	return &types.UnionType{Types: members}
}
