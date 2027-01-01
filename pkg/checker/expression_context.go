package checker

import (
	"github.com/nooga/paserati/pkg/parser"
	"github.com/nooga/paserati/pkg/types"
)

// chainedCall is the call an optional chain ends in, whose value is that of
// the whole chain: the map(f) of `xs?.list.map(f)`. It is nil if e is another
// expression, or a chain that ends otherwise.
func chainedCall(e parser.Expression) *parser.CallExpression {
	var rest parser.Expression
	switch e := e.(type) {
	case *parser.OptionalChainingExpression:
		rest = e.Continuation
	case *parser.OptionalIndexExpression:
		rest = e.Continuation
	case *parser.OptionalCallExpression:
		rest = e.Continuation
	}
	call, _ := rest.(*parser.CallExpression)
	return call
}

// visitChainWithContext checks the optional chain node, whose value is
// expected to have the type expected. The call it ends in infers from that as
// one outside a chain does; undefined is what the chain adds.
func (c *Checker) visitChainWithContext(node parser.Expression, expected types.Type) {
	if call := chainedCall(node); call != nil {
		if c.returnContexts == nil {
			c.returnContexts = map[*parser.CallExpression]types.Type{}
		}
		c.returnContexts[call] = types.RemoveNullishTypes(expected)
		defer delete(c.returnContexts, call)
	}
	c.visit(node)
}

// describedPart is t, the contextual type of an object literal, without the
// members that say nothing about its properties: object, and a type parameter
// that no more is known of (`T & { on(e: Event): void }`, T extends object).
func describedPart(t *types.IntersectionType) types.Type {
	rest := make([]types.Type, 0, len(t.Types))
	for _, m := range t.Types {
		if tp, ok := m.(*types.TypeParameterType); ok && tp.Parameter != nil && tp.ThisOf == nil {
			if constraint := tp.Parameter.Constraint; constraint == nil || constraint == types.NonPrimitive || constraint == types.Unknown {
				continue
			}
		}
		if m != types.NonPrimitive {
			rest = append(rest, m)
		}
	}
	switch len(rest) {
	case len(t.Types), 0:
		return t
	case 1:
		return rest[0]
	}
	return types.NewIntersectionType(rest...)
}
