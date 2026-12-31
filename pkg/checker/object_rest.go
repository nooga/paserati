package checker

import (
	"slices"
	"strings"

	"github.com/nooga/paserati/pkg/parser"
	"github.com/nooga/paserati/pkg/types"
	"github.com/nooga/paserati/pkg/vm"
)

// objectRestType is what `...r` of an object pattern takes of source, whose
// keys are the pattern's other keys: its remaining spreadable properties and
// its index signatures, for each member of a union. What is left of a generic
// source is an Omit of it (tsc's getRestType).
func (c *Checker) objectRestType(source types.Type, keys []parser.Expression) types.Type {
	return c.restOf(source, c.patternKeyTypes(keys), 0)
}

func (c *Checker) restOf(source types.Type, omitted []types.Type, depth int) types.Type {
	if source == nil || source == types.Any || depth > 8 {
		return types.Any
	}
	if source != types.Null && source != types.Undefined {
		source = types.RemoveNullUndefined(source)
	}
	if union, ok := types.GetEffectiveType(source).(*types.UnionType); ok {
		rests := make([]types.Type, len(union.Types))
		for i, member := range union.Types {
			rests[i] = c.restOf(member, omitted, depth+1)
		}
		return types.NewUnionType(rests...)
	}
	obj, isObject := c.destructurableObject(source).(*types.ObjectType)
	var props map[string]types.Type
	var kept []string
	unspreadable := slices.Clone(omitted)
	if isObject {
		props = spreadableProps(obj)
		for _, name := range obj.EffectivePropertyNames() {
			key := obj.KeyType(name)
			if props[name] != nil && !isNonPublicMember(obj, name) &&
				!slices.ContainsFunc(omitted, func(k types.Type) bool { return c.omitsKey(k, name, key) }) {
				kept = append(kept, name)
			} else if !strings.HasPrefix(name, "#") {
				unspreadable = append(unspreadable, key)
			}
		}
	}
	if c.isGenericObject(source, 0) || slices.ContainsFunc(omitted, isGenericKey) {
		if len(unspreadable) == 0 {
			return source
		}
		if omit, ok := c.globalGeneric("Omit"); ok {
			return c.instantiateGenericType(omit, []types.Type{source, types.NewUnionType(unspreadable...)}, nil)
		}
	}
	rest := types.NewObjectType()
	if !isObject {
		if element := types.ElementOf(source); element != nil {
			rest.IndexSignatures = []*types.IndexSignature{{KeyType: types.Number, ValueType: element}}
		}
		return rest
	}
	for _, name := range kept {
		rest.SetProperty(name, props[name])
		if obj.IsPropertyOptional(name) {
			if rest.OptionalProperties == nil {
				rest.OptionalProperties = map[string]bool{}
			}
			rest.OptionalProperties[name] = true
		}
	}
	for _, sig := range obj.IndexSigs() {
		if sig.Synthetic {
			continue
		}
		rest.IndexSignatures = append(rest.IndexSignatures, &types.IndexSignature{KeyType: sig.KeyType, ValueType: sig.ValueType})
	}
	return rest
}

// isNonPublicMember reports whether name is a private or protected member of
// obj, which a rest leaves out.
func isNonPublicMember(obj *types.ObjectType, name string) bool {
	info := obj.GetMemberAccessInfo(name)
	return info != nil && info.AccessLevel != types.AccessPublic
}

// omitsKey reports whether a pattern key of type k takes the property name,
// whose key has type key.
func (c *Checker) omitsKey(k types.Type, name string, key *types.LiteralType) bool {
	if lit, ok := k.(*types.LiteralType); ok {
		return lit.Value.ToString() == name
	}
	return k != types.Any && c.rel.IsAssignable(key, k)
}

// patternKeyTypes is the type of each key an object pattern names.
func (c *Checker) patternKeyTypes(keys []parser.Expression) []types.Type {
	var omitted []types.Type
	for _, key := range keys {
		if name, ok := literalPatternKey(key); ok {
			omitted = append(omitted, &types.LiteralType{Value: vm.String(name)})
			continue
		}
		switch k := key.(type) {
		case *parser.NumberLiteral:
			omitted = append(omitted, &types.LiteralType{Value: vm.String(jsNumberKey(k.Value))})
		case *parser.ComputedPropertyName:
			t := k.Expr.GetComputedType()
			if t == nil {
				c.speculate(func() { c.visit(k.Expr) })
				t = k.Expr.GetComputedType()
			}
			if t != nil {
				omitted = append(omitted, t)
			}
		}
	}
	return omitted
}

// declaredPatternKeys and literalPatternKeys are the keys an object pattern
// names, besides its rest: of a declaration's pattern, and of one nested in
// another, which is a raw ObjectLiteral with its rest as a SpreadElement key.
func declaredPatternKeys(props []*parser.DestructuringProperty) []parser.Expression {
	var keys []parser.Expression
	for _, prop := range props {
		if prop != nil && prop.Key != nil {
			keys = append(keys, prop.Key)
		}
	}
	return keys
}

func nestedPatternKeys(pattern *parser.ObjectLiteral) []parser.Expression {
	var keys []parser.Expression
	for _, prop := range pattern.Properties {
		if prop == nil {
			continue
		}
		if _, isRest := prop.Key.(*parser.SpreadElement); !isRest {
			keys = append(keys, prop.Key)
		}
	}
	return keys
}

// isGenericKey reports whether a key of type t is known only once a type
// parameter is.
func isGenericKey(t types.Type) bool {
	switch tt := t.(type) {
	case *types.TypeParameterType, *types.KeyofType, *types.IndexedAccessType, *types.ConditionalType:
		return true
	case *types.UnionType:
		return slices.ContainsFunc(tt.Types, isGenericKey)
	case *types.IntersectionType:
		return slices.ContainsFunc(tt.Types, isGenericKey)
	}
	return false
}

// isGenericObject reports whether the properties of t are known only once a
// type parameter is (tsc's isGenericObjectType).
func (c *Checker) isGenericObject(t types.Type, depth int) bool {
	if depth > 8 {
		return false
	}
	switch tt := t.(type) {
	case *types.TypeParameterType, *types.IndexedAccessType, *types.ConditionalType:
		return true
	case *types.IntersectionType:
		return slices.ContainsFunc(tt.Types, func(m types.Type) bool { return c.isGenericObject(m, depth+1) })
	case *types.MappedType:
		// Of `[P in keyof T]`, `[P in K]`, `[P in Exclude<keyof T, K>]`.
		if k, ok := tt.ConstraintType.(*types.KeyofType); ok {
			return c.isGenericObject(k.OperandType, depth+1)
		}
		return isGenericKey(tt.ConstraintType)
	}
	return false
}

// globalGeneric is the built-in generic type name, whatever the program calls
// by that name.
func (c *Checker) globalGeneric(name string) (*types.GenericType, bool) {
	env := c.env
	for env.outer != nil {
		env = env.outer
	}
	t, _ := env.ResolveType(name)
	generic, ok := t.(*types.GenericType)
	return generic, ok
}
