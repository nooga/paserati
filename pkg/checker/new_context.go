package checker

import (
	"slices"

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

// anyInstanceOf is what sig, a construct signature, makes, with any for its
// own type parameters (the type of a constructor's prototype in tsc).
func (c *Checker) anyInstanceOf(sig *types.Signature) types.Type {
	if sig.ReturnType == nil || len(sig.TypeParameters) == 0 {
		return sig.ReturnType
	}
	open := make(map[string]types.Type, len(sig.TypeParameters))
	for _, tp := range sig.TypeParameters {
		open[tp.Name] = types.Any
	}
	return c.substituteTypes(sig.ReturnType, open)
}

// enterPromiseExecutor notes the parameters of the function node, if it is
// `new Promise(function)`, is given, until the function returned is called.
func (c *Checker) enterPromiseExecutor(node *parser.NewExpression) func() {
	outer := c.promiseExecutorParams
	if id, ok := node.Constructor.(*parser.Identifier); ok && id.Value == "Promise" && len(node.Arguments) > 0 {
		params, _ := functionParameters(node.Arguments[0])
		for _, p := range params {
			if p != nil && p.Name != nil {
				c.promiseExecutorParams = append(slices.Clip(c.promiseExecutorParams), p.Name.Value)
			}
		}
	}
	return func() { c.promiseExecutorParams = outer }
}

// missingVoid reports whether a call that lacks an argument is one of a
// promise executor's `resolve` (tsc's isPromiseResolveArityError).
func (c *Checker) missingVoid(node parser.Node) bool {
	call, ok := node.(*parser.CallExpression)
	if !ok {
		return false
	}
	id, ok := call.Function.(*parser.Identifier)
	return ok && slices.Contains(c.promiseExecutorParams, id.Value)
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
