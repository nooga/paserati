package checker

import (
	"github.com/nooga/paserati/pkg/parser"
	"github.com/nooga/paserati/pkg/types"
)

// The type of `this` in the methods of an object literal, as tsc's
// getContextualThisParameterType gives it: T when the literal's contextual
// type, or that of a literal it is a property value of, has ThisType<T>; else
// the contextual type; else the type of the literal itself.

// literalContext is what the context of an object literal says about `this`.
type literalContext struct {
	node *parser.ObjectLiteral
	// marker is T of the ThisType<T> that applies, contextual the literal's
	// contextual type. Either may be nil.
	marker, contextual types.Type
	// inference is set for an argument of a call still being inferred, and
	// the literals in it.
	inference *argInference
}

// noteLiteralContext records the contextual type of node, about to be checked.
func (c *Checker) noteLiteralContext(node *parser.ObjectLiteral, contextual types.Type) {
	ctx := literalContext{node: node}
	if c.literalCtx.node == node {
		ctx = c.literalCtx
	}
	ctx.contextual = contextual
	if marker := c.thisTypeMarker(contextual); marker != nil {
		ctx.marker = marker
	}
	c.literalCtx = ctx
}

// takeLiteralContext returns the context recorded for node.
func (c *Checker) takeLiteralContext(node *parser.ObjectLiteral) literalContext {
	ctx := c.literalCtx
	c.literalCtx = literalContext{}
	if ctx.node != node {
		return literalContext{node: node}
	}
	return ctx
}

// passLiteralContext hands what applies to the literals inside a literal on to
// value when that is the literal of one of its properties.
func (c *Checker) passLiteralContext(ctx literalContext, value parser.Expression) {
	if inner, ok := value.(*parser.ObjectLiteral); ok {
		c.literalCtx = literalContext{node: inner, marker: ctx.marker, inference: ctx.inference}
	}
}

// literalThisType is the `this` the context gives the literal's methods, or nil when
// it has none.
func (c *Checker) literalThisType(ctx literalContext) types.Type {
	t := ctx.marker
	if t == nil && ctx.contextual != nil {
		t = c.nonNullableContext(ctx.contextual)
	}
	if t == nil {
		return nil
	}
	if !c.noImplicitThis {
		return types.Any
	}
	t = c.inferred(ctx.inference, t)
	if mentionsParameter(t) {
		// FIXME: tsc reads this as the type parameter, or as what is
		// inferred for it from this very literal.
		return types.Any
	}
	return t
}

// nonNullableContext is a contextual type without null and undefined.
func (c *Checker) nonNullableContext(t types.Type) types.Type {
	union, ok := t.(*types.UnionType)
	if !ok {
		return t
	}
	var members []types.Type
	for _, m := range union.Types {
		if m != types.Null && m != types.Undefined {
			members = append(members, m)
		}
	}
	return types.NewUnionType(members...)
}

// thisTypeMarker is T when t is ThisType<T> or an intersection with one.
func (c *Checker) thisTypeMarker(t types.Type) types.Type {
	switch tt := t.(type) {
	case *types.InstantiatedType:
		if tt.Generic == types.ThisTypeGeneric && len(tt.TypeArguments) == 1 {
			return tt.TypeArguments[0]
		}
	case *types.ObjectType:
		if (tt.Instantiates == types.ThisTypeGeneric || tt.Instantiates == nil && tt.GenericName == "ThisType") && len(tt.GenericArgs) == 1 {
			return tt.GenericArgs[0]
		}
	case *types.IntersectionType:
		for _, m := range tt.Types {
			if marker := c.thisTypeMarker(m); marker != nil {
				return marker
			}
		}
	case *types.UnionType:
		for _, m := range tt.Types {
			if marker := c.thisTypeMarker(m); marker != nil {
				return marker
			}
		}
	}
	return nil
}

// bindsOwnThis reports whether value, a property of an object literal, is a
// function with a `this` of its own.
func bindsOwnThis(value parser.Expression) bool {
	switch value.(type) {
	case *parser.FunctionLiteral, *parser.ShorthandMethod, *parser.MethodDefinition:
		return true
	}
	return false
}
