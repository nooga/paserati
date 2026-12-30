package checker

import (
	"github.com/nooga/paserati/pkg/types"
	"github.com/nooga/paserati/pkg/vm"
)

// expandRemappedType expands `{ [P in K as N]: T }`: each key gives the
// members N names for it, none when N is never (tsc's
// resolveMappedTypeMembers). nil while a name is not known yet.
func (c *Checker) expandRemappedType(mt *types.MappedType) types.Type {
	// The keys with their modifiers: the same mapping with neither names nor
	// a template of its own, whose members are their own keys.
	identity := *mt
	identity.NameType, identity.Alias = nil, nil
	identity.ValueType = &types.TypeParameterType{Parameter: &types.TypeParameter{Name: mt.TypeParameter}}
	others := c.otherMappedKeys(mt.ConstraintType)
	keys, ok := c.expandMappedType(&identity).(*types.ObjectType)
	if !ok && len(others) > 0 {
		keys, ok = types.NewObjectType(), true
	}
	if !ok {
		return nil
	}

	result := types.NewObjectType()
	optional, readonly := map[string]bool{}, map[string]bool{}
	var indexSigs []*types.IndexSignature
	keyless := map[*types.ObjectType]*types.ObjectType{} // see substituteMappedKey
	add := func(key types.Type, isOptional, isReadonly bool) bool {
		names, ok := c.mappedKeyNames(mt, key, keyless)
		if !ok {
			return false
		}
		if len(names) == 0 {
			return true
		}
		value := c.substituteMappedKey(mt.ValueType, mt.TypeParameter, key, keyless)
		if value == nil {
			value = types.Any
		}
		if mt.OptionalModifier == "-" {
			value = removeUndefinedMember(value)
		}
		for _, name := range names {
			if lit, isLit := name.(*types.LiteralType); isLit {
				prop := literalKeyName(lit)
				if prev, exists := result.Props()[prop]; exists {
					// Several keys under one name: any of their values.
					result.SetProperty(prop, types.NewUnionType(prev, value))
					continue
				}
				result.SetProperty(prop, value)
				optional[prop], readonly[prop] = isOptional, isReadonly
				continue
			}
			if isOptional {
				value = types.NewUnionType(value, types.Undefined)
			}
			indexSigs = append(indexSigs, &types.IndexSignature{KeyType: name, ValueType: value, Readonly: isReadonly})
		}
		return true
	}
	for _, prop := range keys.PropertyNames() {
		if !add(keys.Props()[prop], keys.IsPropertyOptional(prop), keys.ReadOnlyProps()[prop]) {
			return nil
		}
	}
	for _, sig := range keys.IndexSigs() {
		if !add(sig.KeyType, mt.OptionalModifier == "+", sig.Readonly) {
			return nil
		}
	}
	for _, key := range others {
		if !add(key, mt.OptionalModifier == "+", mt.ReadonlyModifier == "+") {
			return nil
		}
	}
	result.Materialize()
	result.OptionalProperties = optional
	result.ReadOnlyProperties = readonly
	result.IndexSignatures = indexSigs
	return result
}

// otherMappedKeys are the members of a mapped type's constraint that are not
// property keys themselves, which an `as` clause may name:
// `{ [E in Event as E["kind"]]: (e: E) => void }`.
func (c *Checker) otherMappedKeys(constraint types.Type) []types.Type {
	if constraint == nil {
		return nil
	}
	constraint = c.settleType(constraint)
	members := []types.Type{constraint}
	if u, ok := constraint.(*types.UnionType); ok {
		members = u.Types
	}
	var others []types.Type
	for _, m := range members {
		switch m.(type) {
		case *types.ObjectType, *types.InstantiatedType, *types.ArrayType, *types.TupleType, *types.IntersectionType:
			others = append(others, m)
		}
	}
	return others
}

// mappedKeyNames is what the name type of mt makes of one key: string and
// number literals, and the primitives that give index signatures. ok is
// false while the name depends on a type parameter.
func (c *Checker) mappedKeyNames(mt *types.MappedType, key types.Type, keyless map[*types.ObjectType]*types.ObjectType) (names []types.Type, ok bool) {
	var collect func(t types.Type) bool
	collect = func(t types.Type) bool {
		switch tt := t.(type) {
		case *types.UnionType:
			for _, m := range tt.Types {
				if !collect(m) {
					return false
				}
			}
			return true
		case *types.LiteralType:
			if literalKeyName(tt) != "" || tt.Value.Type() == vm.TypeString {
				names = append(names, tt)
			}
			return true
		case *types.TemplateLiteralType:
			// FIXME: a pattern (`get${string}`) is an index signature of its
			// own in tsc, which index signatures here cannot say.
			return !c.typeContainsTypeParameter(tt)
		}
		switch t {
		case types.Never:
			return true
		case types.Any:
			names = append(names, types.String)
			return true
		case types.String, types.Number, types.Symbol:
			names = append(names, t)
			return true
		}
		return false
	}
	name := c.settleType(c.substituteMappedKey(mt.NameType, mt.TypeParameter, key, keyless))
	ok = collect(name)
	return names, ok
}

// literalKeyName is the property a string or number literal type names, or
// "" for other literals.
func literalKeyName(lit *types.LiteralType) string {
	switch {
	case lit.Value.Type() == vm.TypeString:
		return lit.Value.AsString()
	case lit.Value.IsNumber():
		return jsNumberKey(lit.Value.ToFloat())
	}
	return ""
}
