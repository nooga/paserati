package checker

import (
	"github.com/nooga/paserati/pkg/types"
	"github.com/nooga/paserati/pkg/vm"
)

// widenCandidate widens an argument's type t to a candidate for tp. The
// literal members of an object literal that tp's constraint types by a
// literal type stay: `{ id: true }` for `M extends { id?: true }` infers
// { id: true }, as tsc checks it with the constraint as its context
// (isLiteralOfContextualType).
func (c *Checker) widenCandidate(t types.Type, tp *types.TypeParameter) types.Type {
	widened := c.rel.DeeplyWidenType(t)
	if tp == nil || tp.Constraint == nil || tp.Constraint == types.Any || !hasLiteralMember(t, 0) {
		return widened
	}
	return c.keepContextualLiterals(t, widened, c.constraintOf(tp), 0)
}

// hasLiteralMember reports whether t is an object literal's type with a
// literal type among its members, at any depth.
func hasLiteralMember(t types.Type, depth int) bool {
	obj, ok := t.(*types.ObjectType)
	if !ok || depth > 4 || obj.IsInterface || obj.ClassMeta != nil || obj.IsCallable() {
		return false
	}
	for _, p := range obj.Props() {
		if _, isLit := p.(*types.LiteralType); isLit || hasLiteralMember(p, depth+1) {
			return true
		}
	}
	return false
}

func (c *Checker) keepContextualLiterals(t, widened, context types.Type, depth int) types.Type {
	src, ok := t.(*types.ObjectType)
	out, isObj := widened.(*types.ObjectType)
	if !ok || !isObj || depth > 4 {
		return widened
	}
	kept := map[string]types.Type{}
	for _, name := range src.PropertyNames() {
		p := src.Props()[name]
		_, isLit := p.(*types.LiteralType)
		if !isLit && !hasLiteralMember(p, depth+1) {
			continue
		}
		want := c.contextualMember(context, name)
		if want == nil {
			continue
		}
		if isLit {
			if admitsLiteral(want, p.(*types.LiteralType), 0) {
				kept[name] = &types.LiteralType{Value: p.(*types.LiteralType).Value, Regular: true}
			}
		} else if nested := c.keepContextualLiterals(p, out.Props()[name], want, depth+1); nested != out.Props()[name] {
			kept[name] = nested
		}
	}
	if len(kept) == 0 {
		return widened
	}
	cp := cloneObjectTypeWithTypes(out, func(p types.Type) types.Type { return p })
	for name, p := range kept {
		cp.Props()[name] = p
	}
	return cp
}

// contextualMember is the type context gives a member, nil for none. The
// members of a mapped type over keys not known yet are its template's, unless
// the parameter intersects T with more (`M & Record<Exclude<keyof M, K>, never>`
// over an unknown K gives no context in tsc either).
func (c *Checker) contextualMember(context types.Type, name string) types.Type {
	if ia, ok := context.(*types.IndexedAccessType); ok {
		context = c.elementConstraint(ia)
	}
	if objs := c.targetObjects(context); len(objs) > 0 {
		if t, ok := c.targetPropertyType(objs, name); ok {
			return t
		}
		return nil
	}
	if _, bare := c.inferTopParam.(*types.TypeParameterType); !bare {
		return nil
	}
	if mt, ok := c.resolveStructural(context).(*types.MappedType); ok {
		return mt.ValueType
	}
	return nil
}

// admitsLiteral reports whether a contextual type keeps a literal of lit's
// kind from widening: it is, or contains, a literal type of that kind, or
// for strings a keyof or template literal type. boolean is true | false.
func admitsLiteral(context types.Type, lit *types.LiteralType, depth int) bool {
	if depth > 4 {
		return false
	}
	anyMember := func(ts []types.Type) bool {
		for _, m := range ts {
			if admitsLiteral(m, lit, depth+1) {
				return true
			}
		}
		return false
	}
	isString := lit.Value.Type() == vm.TypeString
	switch ct := context.(type) {
	case *types.LiteralType:
		return ct.Value.Type() == lit.Value.Type() || isNumericValue(ct.Value) && isNumericValue(lit.Value)
	case *types.UnionType:
		return anyMember(ct.Types)
	case *types.IntersectionType:
		return anyMember(ct.Types)
	case *types.KeyofType, *types.TemplateLiteralType:
		return isString
	case *types.TypeParameterType:
		return ct.Parameter != nil && hasPrimitiveConstraint(ct.Parameter.Constraint)
	}
	return context == types.Boolean && lit.Value.Type() == vm.TypeBoolean
}
