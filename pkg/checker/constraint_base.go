package checker

import (
	"fmt"
	"reflect"
	"slices"

	"github.com/nooga/paserati/pkg/errors"
	"github.com/nooga/paserati/pkg/parser"
	"github.com/nooga/paserati/pkg/types"
	"github.com/nooga/paserati/pkg/vm"
)

// withTrueBranchConstraint runs fn (resolving the true branch of a
// conditional type) with the check type parameter known to also satisfy the
// extends type: in `T extends X ? A<T> : B`, T is a T & X in A<T>, as tsc's
// substitution types make it.
func (c *Checker) withTrueBranchConstraint(checkType, extendsType types.Type, fn func()) {
	tp, ok := checkType.(*types.TypeParameterType)
	if !ok || tp.Parameter == nil || extendsType == nil || types.MentionsInfer(extendsType) {
		fn()
		return
	}
	if c.trueBranchConstraints == nil {
		c.trueBranchConstraints = map[*types.TypeParameter][]types.Type{}
	}
	p := tp.Parameter
	c.trueBranchConstraints[p] = append(c.trueBranchConstraints[p], extendsType)
	defer func() { c.trueBranchConstraints[p] = c.trueBranchConstraints[p][:len(c.trueBranchConstraints[p])-1] }()
	fn()
}

// baseConstraint is what a generic type argument is known to be, for checking
// it against a type parameter's constraint (tsc's base constraint): a type
// parameter's constraint (and the extends types of the conditional true
// branches it is in), an indexed access into such a type, and either branch
// of a deferred conditional type. It returns nil when nothing is known that
// could fail a constraint (an `infer` placeholder, whose implied constraint
// is not computed here), and t itself when t is not generic.
func (c *Checker) baseConstraint(t types.Type, depth int) types.Type {
	if t == nil || depth > 8 {
		return t
	}
	switch tt := t.(type) {
	case *types.InferType:
		if tt.Constraint != nil {
			return c.baseConstraint(tt.Constraint, depth+1)
		}
		return nil
	case *types.TypeParameterType:
		if tt.Parameter == nil {
			return t
		}
		var parts []types.Type
		constraint := tt.Parameter.Constraint
		if tt.ThisOf != nil {
			constraint = tt.ThisOf
		}
		if c.apparentDepth > 0 && tt.ThisOf == nil {
			constraint = c.constraintOf(tt.Parameter)
		}
		if constraint != nil {
			parts = append(parts, constraint)
		}
		parts = append(parts, c.trueBranchConstraints[tt.Parameter]...)
		switch len(parts) {
		case 0:
			return types.Unknown
		case 1:
			return c.baseConstraint(parts[0], depth+1)
		}
		return c.baseConstraint(types.NewIntersectionType(parts...), depth+1)
	case *types.IndexedAccessType:
		if r := c.indexedMappedConstraint(t); r != t {
			return c.baseConstraint(r, depth+1)
		}
		if r := c.simplifiedIndexedAccess(tt, depth); r != nil {
			return c.baseConstraint(r, depth+1)
		}
		obj := c.baseConstraint(tt.ObjectType, depth+1)
		idx := c.baseConstraint(tt.IndexType, depth+1)
		if obj == nil || idx == nil {
			return nil
		}
		if obj == tt.ObjectType && idx == tt.IndexType {
			return t
		}
		if obj == types.Any {
			return types.Any // any[K] is any
		}
		if r := c.computeIndexedAccessType(c.expandIfMappedType(obj), idx); r != nil {
			if _, still := r.(*types.IndexedAccessType); still {
				return c.baseConstraint(r, depth+1)
			}
			return r
		}
		// Opts[keyof T] (T[K] of `[K in keyof T]` with T extends Opts) reads
		// Opts's string index signature.
		if mentionsKeyof(idx) {
			if o, ok := obj.(*types.ObjectType); ok {
				for _, sig := range o.IndexSigs() {
					if sig.KeyType == types.String {
						return sig.ValueType
					}
				}
			}
		}
		return &types.IndexedAccessType{ObjectType: obj, IndexType: idx}
	case *types.ConditionalType:
		// tsc's default constraint of a conditional type: the true branch
		// with its `infer` placeholders inferred from the check type's
		// constraint, and a branch that is any leaves the other alone
		// (`TOptions['errorFormatter'] extends ErrorFormatter<any, infer S>
		// ? S : DefaultErrorShape` against an ErrorFormatter<C, any>).
		trueType := tt.TrueType
		if !types.MentionsInfer(trueType) {
			// Nothing to infer (and inferring is costly).
		} else if inferred, done := c.conditionalTrueConstraints[tt]; done {
			trueType = inferred
		} else if check := c.baseConstraint(tt.CheckType, depth+1); check != nil && check != tt.CheckType {
			members := []types.Type{check}
			if u, ok := check.(*types.UnionType); ok {
				members = u.Types
			}
			inferences := map[string]types.Type{}
			for _, m := range members {
				c.inferFromConditional(m, tt.ExtendsType, inferences)
			}
			if len(inferences) > 0 {
				trueType = c.substituteInferredTypes(trueType, inferences)
				// Kept once something is inferred: a check type whose
				// constraint is not known yet (an import cycle still
				// declaring it) is asked again later.
				if c.conditionalTrueConstraints == nil {
					c.conditionalTrueConstraints = map[*types.ConditionalType]types.Type{}
				}
				c.conditionalTrueConstraints[tt] = trueType
			}
		}
		var tb types.Type
		if (trueType == tt.CheckType || trueType.Equals(tt.CheckType)) && !types.MentionsInfer(tt.ExtendsType) {
			// The check type in its own true branch is known to extend the
			// extends type (tsc's substitution type): `V extends Proc ? V`
			// is a Proc.
			tb = c.baseConstraint(tt.ExtendsType, depth+1)
			if check := c.baseConstraint(tt.CheckType, depth+1); check != nil && tb != nil && check != types.Unknown {
				tb = types.NewIntersectionType(check, tb)
			}
		} else {
			tb = c.baseConstraint(trueType, depth+1)
		}
		fb := c.baseConstraint(tt.FalseType, depth+1)
		if tb == nil || fb == nil {
			return nil
		}
		if tb == types.Any {
			return fb
		}
		if fb == types.Any {
			return tb
		}
		return types.NewUnionType(tb, fb)
	case *types.UnionType:
		members := make([]types.Type, len(tt.Types))
		changed := false
		for i, m := range tt.Types {
			members[i] = c.baseConstraint(m, depth+1)
			if members[i] == nil {
				return nil
			}
			changed = changed || members[i] != m
		}
		if changed {
			return types.NewUnionType(members...)
		}
	}
	return t
}

// simplifiedIndexedAccess is the access of a generic mapped type or of an
// intersection holding one, read through its parts (tsc's
// getSimplifiedIndexedAccessType): `{ [K in C]: X }[I]` is X with K bound to
// I, and `(A & B)[I]` is `A[I] & B[I]`. nil when ia is neither.
func (c *Checker) simplifiedIndexedAccess(ia *types.IndexedAccessType, depth int) types.Type {
	switch obj := ia.ObjectType.(type) {
	case *types.MappedType:
		if obj.NameType != nil || obj.ValueType == nil {
			return nil
		}
		value := c.substituteTypes(obj.ValueType, map[string]types.Type{obj.TypeParameter: ia.IndexType})
		// Partial<Record<K, V>>[K] is Record<K, V>[K], which is V.
		if inner, ok := value.(*types.IndexedAccessType); ok && depth < 10 {
			if m, ok := inner.ObjectType.(*types.MappedType); ok && m.OptionalModifier != "-" {
				if t := c.simplifiedIndexedAccess(inner, depth+1); t != nil {
					value = t
				}
			}
		}
		if obj.OptionalModifier == "+" {
			return types.NewUnionType(value, types.Undefined)
		}
		return value
	case *types.IntersectionType:
		if !slices.ContainsFunc(obj.Types, isGenericObject) {
			return nil
		}
		members := make([]types.Type, len(obj.Types))
		for i, m := range obj.Types {
			members[i] = c.baseConstraint(&types.IndexedAccessType{ObjectType: m, IndexType: ia.IndexType}, depth+1)
			if members[i] == nil {
				return nil
			}
		}
		return types.NewIntersectionType(members...)
	}
	return nil
}

// isGenericObject reports whether t is an object type only a type argument
// gives: a type parameter, an access, or a mapped type not expanded yet.
func isGenericObject(t types.Type) bool {
	switch t.(type) {
	case *types.TypeParameterType, *types.IndexedAccessType, *types.MappedType, *types.ConditionalType:
		return true
	}
	return false
}

// mentionsKeyof reports whether every value of the index type t is a key some
// `keyof` gives: `keyof T`, or one narrowed by a filter (`keyof T & "a"`).
func mentionsKeyof(t types.Type) bool {
	switch tt := t.(type) {
	case *types.KeyofType:
		return true
	case *types.IntersectionType:
		return slices.ContainsFunc(tt.Types, mentionsKeyof)
	case *types.UnionType:
		return !slices.ContainsFunc(tt.Types, func(m types.Type) bool { return !mentionsKeyof(m) })
	}
	return false
}

// satisfiesTypeArgConstraint reports whether a type argument satisfies its
// parameter's constraint, directly or through its base constraint.
// Unlike a call's (satisfiesConstraint), a type reference's argument is held
// against the constraint as written, its `this` the constraint itself (tsc's
// checkTypeArgumentConstraints).
func (c *Checker) satisfiesTypeArgConstraint(arg, constraint types.Type) func() bool {
	return func() bool {
		// Computed when asked: a deferred check runs once the types the
		// base constraint goes through are declared.
		base := c.baseConstraint(arg, 0)
		if base == nil || c.isAssignableWithExpansion(arg, constraint) {
			return true
		}
		base = c.ownInstance(base, constraint)
		return base != arg && (c.isAssignableWithExpansion(base, constraint) || c.isAssignableWithExpansion(c.withThisArgument(base, arg), constraint))
	}
}

// typeArgNode is the node of type argument i, or of the whole reference where
// it was left out.
func (c *Checker) typeArgNode(nodes []parser.Expression, i int) parser.Node {
	if i < len(nodes) && nodes[i] != nil {
		return nodes[i]
	}
	if c.typeRefNode != nil {
		return c.typeRefNode
	}
	return nil
}

// deferTypeofArgument checks arg, `(typeof x)["k"]` in an alias resolved
// before x has a type, against param's constraint once it has one.
func (c *Checker) deferTypeofArgument(arg types.Type, param *types.TypeParameter, substitution map[string]types.Type, node parser.Node) {
	if node == nil {
		return
	}
	c.deferRelationCheck(func() {
		settled := c.resolveDeferredTypeofIndex(arg, true)
		if c.reachesUnresolvedTypeof(settled, 0) {
			return
		}
		constraint := c.substituteTypes(param.Constraint, substitution)
		if !c.satisfiesTypeArgConstraint(settled, constraint)() {
			c.addErrorWithCode(node, errors.TS2344, fmt.Sprintf(
				"Type '%s' does not satisfy the constraint '%s'.", settled.String(), constraint.String()))
		}
	})
}

// deferTypeParamDefaultCheck checks the default of a class's or interface's
// type parameter against its constraint once every declaration is in place:
// it may name a class declared later (`class List<T extends Item = Entry>`,
// `class Entry extends List`).
func (c *Checker) deferTypeParamDefaultCheck(node parser.Expression, def, constraint types.Type) {
	if constraint == nil {
		return
	}
	c.deferRelationCheck(func() {
		if !c.satisfiesTypeArgConstraint(def, constraint)() {
			c.reportTypeParamDefault(node, def, constraint)
		}
	})
}

func (c *Checker) reportTypeParamDefault(node parser.Expression, def, constraint types.Type) {
	c.addErrorWithCode(node, errors.TS2344, fmt.Sprintf(
		"Type '%s' does not satisfy the constraint '%s'.", def.String(), constraint.String()))
}

// ownInstance is t, the constraint of a `this` written inside a generic
// interface, as the interface instantiated with its own type parameters when
// target is an instance of it too: the body t is holds its members' `this`
// unbound, and tsc relates two references to one interface by their arguments.
func (c *Checker) ownInstance(t, target types.Type) types.Type {
	body, ok := t.(*types.ObjectType)
	if !ok || !body.HoldsThisUnbound() {
		return t
	}
	if ref, ok := target.(*types.GenericTypeAliasForwardReference); ok {
		target = c.instantiateAliasReference(ref)
	}
	obj, ok := c.resolveStructural(target).(*types.ObjectType)
	if !ok || interfaceBody(obj.Instantiates) != body {
		return t
	}
	args := make([]types.Type, len(obj.Instantiates.TypeParameters))
	for i, tp := range obj.Instantiates.TypeParameters {
		args[i] = &types.TypeParameterType{Parameter: tp}
	}
	return c.instantiateGenericType(obj.Instantiates, args, nil)
}

// apparentContextualType is a contextual type with its conditional and type
// parameter members replaced by their base constraints (when known), as
// tsc's getApparentTypeOfContextualType maps them.
func (c *Checker) apparentContextualType(t types.Type) types.Type {
	switch tt := t.(type) {
	case *types.ConditionalType, *types.TypeParameterType:
		// Only here (and for an uninferred type parameter) are the call's
		// outer-substituted constraints used: relating with them is costly.
		c.apparentDepth++
		base := c.baseConstraint(t, 0)
		c.apparentDepth--
		if base != nil && base != types.Unknown {
			return base
		}
	case *types.UnionType:
		members := make([]types.Type, len(tt.Types))
		changed := false
		for i, m := range tt.Types {
			members[i] = c.apparentContextualType(m)
			changed = changed || members[i] != m
		}
		if changed {
			return types.NewUnionType(members...)
		}
	case *types.IntersectionType:
		// `T & { on(e: number): void }`: T has what its constraint has.
		var members []types.Type
		for _, m := range tt.Types {
			if tp, ok := m.(*types.TypeParameterType); ok && tp.ThisOf == nil {
				if m = c.apparentContextualType(tp); m == tp || m == types.Any {
					continue
				}
			}
			members = append(members, m)
		}
		if len(members) > 0 && !slices.Equal(members, tt.Types) {
			return types.NewIntersectionType(members...)
		}
	}
	return t
}

// genericMembersConstrained replaces the conditional and generic mapped members
// of an intersection with what is known of them, the apparent type a member is
// read from: `InstanceType<Response> & { req: ... }` (@types/node's
// RequestListener) while Response is not inferred yet reads Response's
// constraint's instances.
func (c *Checker) genericMembersConstrained(t types.Type) types.Type {
	it, ok := t.(*types.IntersectionType)
	if !ok {
		return t
	}
	members := make([]types.Type, len(it.Types))
	changed := false
	for i, m := range it.Types {
		members[i] = m
		if _, isCond := m.(*types.ConditionalType); isCond {
			if base := c.baseConstraint(m, 0); base != nil && base != types.Unknown {
				members[i] = base
				changed = true
			}
		}
		if mt, isMapped := members[i].(*types.MappedType); isMapped {
			if known := c.knownMappedMembers(mt); known != nil {
				members[i] = known
				changed = true
			}
		}
	}
	if !changed {
		return t
	}
	return types.NewIntersectionType(members...)
}

// outerConstraintKey is a type parameter and the outer substitution (by map
// identity) its constraint is substituted by.
type outerConstraintKey struct {
	tp    *types.TypeParameter
	outer uintptr
}

// constraintOf is tp's constraint, substituted by the outer substitution of
// the call being inferred when tp is that call's own type parameter (a method
// of an instantiated generic type: Signature.OuterSubstitution).
func (c *Checker) constraintOf(tp *types.TypeParameter) types.Type {
	if tp == nil || tp.Constraint == nil {
		return nil
	}
	if outer := c.callOuterSubstitution[tp]; outer != nil {
		key := outerConstraintKey{tp, reflect.ValueOf(outer).Pointer()}
		if done, ok := c.outerConstraints[key]; ok {
			return done
		}
		if c.outerConstraints == nil {
			c.outerConstraints = map[outerConstraintKey]types.Type{}
		}
		c.outerConstraints[key] = tp.Constraint // while substituting
		substituted := c.substituteTypes(tp.Constraint, outer)
		c.outerConstraints[key] = substituted
		return substituted
	}
	return tp.Constraint
}

// defaultOf is tp's default, substituted as constraintOf substitutes its
// constraint (`provide<Q = P>()` of an Inst<P>).
func (c *Checker) defaultOf(tp *types.TypeParameter) types.Type {
	outer := c.callOuterSubstitution[tp]
	if tp.Default == nil || outer == nil {
		return tp.Default
	}
	return c.substituteTypes(tp.Default, outer)
}

// withCallOuterSubstitution runs fn with sig's type parameters' constraints
// substituted by its outer substitution.
func (c *Checker) withCallOuterSubstitution(sig *types.Signature, fn func()) {
	if sig == nil || sig.OuterSubstitution == nil {
		fn()
		return
	}
	saved := c.callOuterSubstitution
	c.callOuterSubstitution = make(map[*types.TypeParameter]map[string]types.Type, len(saved)+len(sig.TypeParameters))
	for tp, outer := range saved {
		c.callOuterSubstitution[tp] = outer
	}
	for _, tp := range sig.TypeParameters {
		c.callOuterSubstitution[tp] = sig.OuterSubstitution
	}
	defer func() { c.callOuterSubstitution = saved }()
	fn()
}

// ofUnconstrainedMarker reports whether ia reads from one of the parameters
// made to relate generics with, constrained by nothing: elsewhere such a
// parameter counts as any, but these are only what they are.
func ofUnconstrainedMarker(ia *types.IndexedAccessType) bool {
	object := ia.ObjectType
	for {
		switch t := object.(type) {
		case *types.IndexedAccessType:
			object = t.ObjectType
		case *types.TypeParameterType:
			if t.Parameter == nil || !t.Parameter.Canonical {
				return false
			}
			if t.Parameter.Constraint == nil || t.Parameter.Constraint == types.Unknown {
				return true
			}
			object = t.Parameter.Constraint
		default:
			return false
		}
	}
}

// indexedAccessConstraint is the relation's IndexedConstraint: ia's base
// constraint, worked out once at a time (computing it relates types too).
func (c *Checker) indexedAccessConstraint(ia *types.IndexedAccessType) types.Type {
	if c.inIndexedConstraint {
		return nil
	}
	if ofUnconstrainedMarker(ia) {
		return nil
	}
	c.inIndexedConstraint = true
	defer func() { c.inIndexedConstraint = false }()
	base := c.baseConstraint(ia, 0)
	if again, ok := base.(*types.IndexedAccessType); ok && again.Equals(ia) {
		return nil // circular: `T["x"]` with T extends { x: Map<T["x"]> }
	}
	return base
}

// suspendIndexedConstraint keeps the relation from relating indexed accesses
// through their constraints until the returned func runs: a conditional
// type is decided for every instantiation (tsc's restrictive instantiation),
// so `TRoot['transformer'] extends true` stays deferred for TRoot extends
// { transformer: any }.
func (c *Checker) suspendIndexedConstraint() func() {
	saved := c.inIndexedConstraint
	c.inIndexedConstraint = true
	return func() { c.inIndexedConstraint = saved }
}

// onlyStrings reports whether every value of t, by its constraint, is a
// string.
func (c *Checker) onlyStrings(t types.Type, depth int) bool {
	if depth > 6 || t == nil {
		return false
	}
	base := c.baseConstraint(t, 0)
	switch tt := base.(type) {
	case nil:
		return false
	case *types.LiteralType:
		return tt.Value.Type() == vm.TypeString
	case *types.TemplateLiteralType, *types.StringMappingType:
		return true
	case *types.UnionType:
		return len(tt.Types) > 0 && !slices.ContainsFunc(tt.Types, func(m types.Type) bool { return !c.onlyStrings(m, depth+1) })
	case *types.IntersectionType:
		return slices.ContainsFunc(tt.Types, func(m types.Type) bool { return m == types.String })
	}
	return base == types.String
}
