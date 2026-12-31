package checker

import (
	"github.com/nooga/paserati/pkg/parser"
	"github.com/nooga/paserati/pkg/types"
)

// noteNewTargets records that the type of new.target in the constructor of
// body is the class's.
func (c *Checker) noteNewTargets(body *parser.ClassBody, constructorType types.Type) {
	if body == nil {
		return
	}
	for _, method := range body.Methods {
		if method.Kind != "constructor" || method.Value == nil {
			continue
		}
		for _, param := range method.Value.Parameters {
			if param != nil && param.DefaultValue != nil {
				c.noteNewTargetsIn(param.DefaultValue, constructorType)
			}
		}
		if method.Value.Body != nil {
			c.noteNewTargetsIn(method.Value.Body, constructorType)
		}
	}
}

func (c *Checker) noteNewTargetsIn(node parser.Node, constructorType types.Type) {
	if isNilNode(node) {
		return
	}
	switch n := node.(type) {
	case *parser.FunctionLiteral, *parser.ShorthandMethod, *parser.ClassBody:
		return // has its own
	case *parser.NewTargetExpression:
		if c.newTargets == nil {
			c.newTargets = map[*parser.NewTargetExpression]types.Type{}
		}
		c.newTargets[n] = constructorType
	}
	forEachChildInScope(node, func(child parser.Node) { c.noteNewTargetsIn(child, constructorType) })
}

// newTargetType is the type of new.target: that of the class whose
// constructor it is in, or of a function.
func (c *Checker) newTargetType(node *parser.NewTargetExpression) types.Type {
	if t, ok := c.newTargets[node]; ok {
		return t
	}
	if c.functionName != "" {
		if t, _, found := c.env.Resolve(c.functionName); found {
			if obj, ok := t.(*types.ObjectType); ok && obj.IsCallable() {
				return obj
			}
		}
	}
	if fn, ok := c.env.ResolveType("Function"); ok {
		return fn
	}
	return types.Any
}
