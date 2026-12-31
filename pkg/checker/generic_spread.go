package checker

import (
	"slices"

	"github.com/nooga/paserati/pkg/parser"
	"github.com/nooga/paserati/pkg/types"
)

// genericSpreads are the operands spread in an object literal whose properties
// are known only once a type parameter is. Each stays whole: `{ ...item, error }`
// is `T & { error: ... }` (tsc's getSpreadType).
type genericSpreads struct {
	operands []types.Type
	last     *parser.ObjectProperty // the property of the last operand
}

func (g *genericSpreads) add(prop *parser.ObjectProperty, operand types.Type) {
	g.operands = append(g.operands, operand)
	g.last = prop
}

// withGenericSpreads is the type of the object literal node with the generic
// operands g and own, the type of everything else in it. What follows an
// operand like `T & { x: number }` overrides the known part of it:
// `{ ...o, x: "s" }` is `T & { x: string }`.
// FIXME: tsc puts what comes before an operand before it.
func (c *Checker) withGenericSpreads(node *parser.ObjectLiteral, g *genericSpreads, own *types.ObjectType) types.Type {
	members := slices.Clone(g.operands)
	if len(own.Props()) == 0 && len(own.IndexSigs()) == 0 {
		return types.NewIntersectionType(members...)
	}
	markObjectLiteral(own, node)
	c.keepRegularLiterals(node, own.Props())
	at := slices.Index(node.Properties, g.last)
	if operand, ok := members[len(members)-1].(*types.IntersectionType); ok && at < len(node.Properties)-1 {
		tail := operand.Types[len(operand.Types)-1]
		if known, ok := c.resolveStructural(tail).(*types.ObjectType); ok && !c.isGenericObject(tail, 0) &&
			len(known.CallSigs()) == 0 && len(known.ConstructSigs()) == 0 && len(known.IndexSigs()) == 0 {
			members = append(members[:len(members)-1], operand.Types[:len(operand.Types)-1]...)
			c.spreadBefore(own, known, node.Properties[:at])
		}
	}
	return types.NewIntersectionType(append(members, own)...)
}

// spreadBefore adds the properties of earlier, spread after the properties
// before and ahead of the others of own, to own.
func (c *Checker) spreadBefore(own, earlier *types.ObjectType, before []*parser.ObjectProperty) {
	overridden := map[string]bool{}
	for _, prop := range before {
		if name, ok := staticPropertyName(prop.Key); ok {
			overridden[name] = true
		}
	}
	fields, optional := map[string]types.Type{}, map[string]bool{}
	c.mergeSpread(fields, optional, earlier, false)
	own.Materialize()
	if own.Properties == nil {
		own.Properties = map[string]types.Type{}
	}
	if own.OptionalProperties == nil {
		own.OptionalProperties = map[string]bool{}
	}
	for name, t := range fields {
		mine, has := own.Properties[name]
		switch {
		case !has:
			own.Properties[name] = t
			if optional[name] {
				own.OptionalProperties[name] = true
			}
		case overridden[name] && !optional[name]:
			own.Properties[name] = t
		case overridden[name] || own.OptionalProperties[name]:
			own.Properties[name] = types.NewUnionType(t, mine)
			if !overridden[name] && !optional[name] {
				delete(own.OptionalProperties, name)
			}
		}
	}
}
