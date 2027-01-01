package checker

import (
	"github.com/nooga/paserati/pkg/parser"
	"github.com/nooga/paserati/pkg/types"
)

// passNewContext gives call, the call `new C(...)` is checked as, the type
// the new expression is expected to have. The result takes it back.
func (c *Checker) passNewContext(node *parser.NewExpression, call *parser.CallExpression) func() {
	expected := c.newContexts[node]
	if expected == nil {
		return func() {}
	}
	if c.returnContexts == nil {
		c.returnContexts = map[*parser.CallExpression]types.Type{}
	}
	c.returnContexts[call] = expected
	return func() { delete(c.returnContexts, call) }
}

// visitCollectionArguments checks the arguments of `new ctor(...)`. Those of
// Map and Set are typed by the type the new expression is expected to have:
// `const s: Set<"a" | "b"> = new Set(["a"])` is a Set<"a">.
func (c *Checker) visitCollectionArguments(node *parser.NewExpression, ctor types.Type, explicit []types.Type) {
	context := c.collectionArgumentContext(node, ctor, explicit)
	for i, arg := range node.Arguments {
		if i > 0 || context == nil {
			c.visit(arg)
			continue
		}
		c.visitWithContext(arg, &ContextualType{ExpectedType: context, IsContextual: true, OfParameter: true})
		lit, ok := arg.(*parser.ArrayLiteral)
		if !ok {
			continue
		}
		element := elementContext(context, 0)
		for _, el := range lit.Elements {
			c.keepCollectionLiterals(el, element)
		}
	}
}

// keepCollectionLiterals marks the literal types context asks for in the
// item el, or in the key and value of the entry el, as not widening.
func (c *Checker) keepCollectionLiterals(el parser.Expression, context types.Type) {
	if pair, ok := el.(*parser.ArrayLiteral); ok && isArrayContext(context) {
		for i, part := range pair.Elements {
			c.keepCollectionLiterals(part, elementContext(context, i))
		}
		return
	}
	if el == nil || context == nil {
		return
	}
	if t := el.GetComputedType(); t != nil {
		el.SetComputedType(c.keepContextLiterals(t, context, 0))
	}
}

// collectionArgumentContext is the type the argument of `new Map(...)` and
// `new Set(...)` is expected to have, when the type arguments follow from
// the type of the whole expression.
func (c *Checker) collectionArgumentContext(node *parser.NewExpression, ctor types.Type, explicit []types.Type) types.Type {
	if len(node.Arguments) == 0 {
		return nil
	}
	instance := builtinInstanceOf(ctor)
	if instance == nil || instance.Name != "Map" && instance.Name != "Set" {
		return nil
	}
	if len(explicit) == len(instance.TypeParameters) {
		return collectionArgument(explicit)
	}
	expected := c.newContexts[node]
	if expected == nil || len(explicit) > 0 {
		return nil
	}
	params := make([]types.Type, len(instance.TypeParameters))
	for i, tp := range instance.TypeParameters {
		params[i] = &types.TypeParameterType{Parameter: tp}
	}
	inferred := c.contextInferences(expected, &types.Signature{
		TypeParameters: instance.TypeParameters,
		ReturnType:     c.instantiateGenericType(instance, params, nil),
	})
	args := make([]types.Type, len(params))
	for i, tp := range instance.TypeParameters {
		if args[i] = inferred[tp.Name]; args[i] == nil {
			return nil
		}
	}
	return collectionArgument(args)
}

// collectionArgument is the argument type of the constructor of Set<args> or
// Map<args>, as far as an array literal is concerned.
func collectionArgument(args []types.Type) types.Type {
	element := args[0]
	if len(args) == 2 {
		element = &types.TupleType{ElementTypes: args}
	}
	return &types.ArrayType{ElementType: element}
}

// builtinInstanceOf is the generic type ctor, a built-in constructor with a
// single call signature and no construct signature, makes instances of.
func builtinInstanceOf(ctor types.Type) *types.GenericType {
	if g, ok := ctor.(*types.GenericType); ok {
		ctor = g.Body
	}
	obj, ok := ctor.(*types.ObjectType)
	if !ok || obj == nil || len(obj.ConstructSigs()) > 0 || len(obj.CallSigs()) != 1 {
		return nil
	}
	instance, ok := obj.CallSigs()[0].ReturnType.(*types.GenericType)
	if !ok || len(instance.TypeParameters) == 0 {
		return nil
	}
	return instance
}

// overloadedConstructors are the construct signatures of the class ctor when
// it declares several, each generic in the type parameters of the class.
func overloadedConstructors(ctor types.Type) []*types.Signature {
	var params []*types.TypeParameter
	if g, ok := ctor.(*types.GenericType); ok {
		ctor, params = g.Body, g.TypeParameters
	}
	obj, ok := ctor.(*types.ObjectType)
	if !ok || len(obj.ConstructSigs()) < 1 || obj.ClassMeta == nil || len(obj.ConstructSigs()) == 1 && len(params) == 0 {
		return nil
	}
	if len(params) == 0 {
		return obj.ConstructSigs()
	}
	sigs := make([]*types.Signature, len(obj.ConstructSigs()))
	for i, sig := range obj.ConstructSigs() {
		own := *sig
		own.TypeParameters = params
		sigs[i] = &own
	}
	return sigs
}
