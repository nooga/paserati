package checker

import "github.com/nooga/paserati/pkg/types"

// knownMembers is the relation's KnownMembers: the members of t's constraint,
// or those a generic mapped type has in any case.
func (c *Checker) knownMembers(t types.Type) *types.ObjectType {
	var known types.Type
	switch tt := t.(type) {
	case *types.MappedType:
		return c.knownMappedMembers(tt)
	case *types.IndexedAccessType:
		known = c.indexedAccessConstraint(tt)
	case *types.ConditionalType:
		known = c.rel.ConditionalConstraint(tt)
	case *types.TypeParameterType:
		known = c.baseConstraint(tt, 0)
	}
	switch known {
	case nil:
		return nil
	case types.Unknown, types.Any, types.NonPrimitive:
		return types.NewObjectType()
	}
	if mt, ok := known.(*types.MappedType); ok && known != t {
		return c.knownMappedMembers(mt)
	}
	if obj, ok := c.structuralObject(known); ok {
		return obj
	}
	return nil
}

// knownMappedMembers is the object of the members a mapped type over keys not
// known yet has whatever they turn out to be: those of T's constraint for
// `[P in keyof T]` and `[P in Exclude<keyof T, "id">]`, and none for `[P in K]`
// (tsc's getLowerBoundOfKeyType). nil when that is not modelled.
func (c *Checker) knownMappedMembers(mt *types.MappedType) *types.ObjectType {
	if mt.NameType != nil {
		// FIXME: `as` clauses rename the known keys.
		return nil
	}
	bounds := map[string]types.Type{}
	switch c.boundKeys(mt.ConstraintType, bounds, 0) {
	case keysUnknown:
		return nil
	case keysNone:
		return types.NewObjectType()
	}
	bounded, ok := c.substituteTypes(mt, bounds).(*types.MappedType)
	if !ok {
		return nil
	}
	if obj, ok := c.expandIfMappedType(bounded).(*types.ObjectType); ok {
		return obj
	}
	return nil
}

type keyBound int

const (
	keysUnknown keyBound = iota // not modelled
	keysNone                    // no key is certain
	keysBounded                 // those left once the type parameters are their constraints
)

// boundKeys records in bounds the constraint of the T of each `keyof T` keys
// takes its keys from.
func (c *Checker) boundKeys(keys types.Type, bounds map[string]types.Type, depth int) keyBound {
	if depth > 8 {
		return keysUnknown
	}
	switch k := keys.(type) {
	case *types.TypeParameterType:
		return keysNone
	case *types.KeyofType:
		return c.boundOperand(k.OperandType, bounds, depth+1)
	case *types.ConditionalType:
		if isGenericKey(k.ExtendsType) {
			return keysNone
		}
		return c.boundKeys(k.CheckType, bounds, depth+1)
	}
	return keysUnknown
}

// boundOperand records in bounds the constraints that make t, the operand of a
// `keyof`, an object with known members.
func (c *Checker) boundOperand(t types.Type, bounds map[string]types.Type, depth int) keyBound {
	if depth > 8 {
		return keysUnknown
	}
	switch tt := t.(type) {
	case *types.ObjectType:
		return keysBounded
	case *types.TypeParameterType:
		if tt.Parameter == nil {
			return keysUnknown
		}
		constraint := c.baseConstraint(tt, 0)
		switch constraint {
		case nil, types.Unknown, types.NonPrimitive:
			return keysNone
		}
		if _, isObject := c.structuralObject(constraint); !isObject {
			return keysUnknown
		}
		bounds[tt.Parameter.Name] = constraint
		return keysBounded
	case *types.MappedType:
		if tt.NameType != nil {
			return keysUnknown
		}
		return c.boundKeys(tt.ConstraintType, bounds, depth+1)
	case *types.ConditionalType:
		// `T extends any ? Pick<T, ...> : never` distributes over T.
		if check := c.boundOperand(tt.CheckType, bounds, depth+1); check != keysBounded {
			return check
		}
		if mt, ok := tt.TrueType.(*types.MappedType); ok && tt.FalseType == types.Never {
			return c.boundOperand(mt, bounds, depth+1)
		}
	}
	return keysUnknown
}
