package checker

import (
	"slices"

	"github.com/nooga/paserati/pkg/parser"
	"github.com/nooga/paserati/pkg/types"
)

// Inference between the members of one object literal argument, tsc's
// inferFromIntraExpressionSites: in
//
//	declare function f<T, U>(o: { make: (n: number) => T; use: (t: T) => U }): U
//	f({ make: n => [n], use: t => t.length })
//
// use's parameter has the type make's result gives T.

// argInference is what the members of an object literal argument checked so
// far infer for the type parameters of the call.
type argInference struct {
	params   []*types.TypeParameter
	solution map[*types.TypeParameter]types.Type
}

// visitInferredArgument checks an argument of a call whose type parameters
// params are still being inferred.
func (c *Checker) visitInferredArgument(arg parser.Expression, paramType types.Type, params []*types.TypeParameter) {
	if lit, ok := arg.(*parser.ObjectLiteral); ok {
		c.literalCtx = literalContext{node: lit, inference: &argInference{params: params, solution: map[*types.TypeParameter]types.Type{}}}
	}
	c.visitWithContext(arg, &ContextualType{ExpectedType: paramType, IsContextual: true})
}

// inferred is the contextual type t with what inf has inferred.
func (c *Checker) inferred(inf *argInference, t types.Type) types.Type {
	if inf == nil || t == nil || len(inf.solution) == 0 || !types.MentionsAnyTypeParameter(t, inf.solution) {
		return t
	}
	sig := c.substituteTypeParameters(&types.Signature{ParameterTypes: []types.Type{t}}, inf.solution)
	return sig.ParameterTypes[0]
}

// fixParameters fixes the type parameters that the parameters of fn, a
// context-sensitive function of contextual type t, mention and nothing has
// inferred to their defaults, as tsc does when it assigns fn's parameters
// their types. One that only the result mentions stays open for it to infer.
func (c *Checker) fixParameters(inf *argInference, fn parser.Expression, t types.Type) {
	if inf == nil || t == nil || !c.isContextSensitiveFunction(fn) {
		return
	}
	obj, ok := types.RemoveNullUndefined(t).(*types.ObjectType)
	if !ok || len(obj.CallSigs()) != 1 {
		return
	}
	sig := obj.CallSigs()[0]
	params := &types.Signature{ParameterTypes: sig.ParameterTypes, RestParameterType: sig.RestParameterType}
	mentioned := &types.ObjectType{CallSignatures: []*types.Signature{params}}
	for _, tp := range inf.params {
		if _, known := inf.solution[tp]; known || tp.Default == nil ||
			!types.MentionsAnyTypeParameter(mentioned, map[*types.TypeParameter]types.Type{tp: nil}) {
			continue
		}
		c.applyTypeParameterDefaults(&types.Signature{TypeParameters: []*types.TypeParameter{tp}}, inf.solution)
	}
}

// inferFromMember infers from a member of contextual type expected that was
// found to have type got.
func (c *Checker) inferFromMember(inf *argInference, expected, got types.Type) {
	if inf == nil || expected == nil || len(inf.solution) == len(inf.params) || !mentionsParameter(expected) {
		return
	}
	sig := &types.Signature{ParameterTypes: []types.Type{expected}}
	for tp, t := range c.solveTypeParameterConstraints(c.collectTypeParameterConstraints(sig, []types.Type{got})) {
		if _, known := inf.solution[tp]; known || !slices.Contains(inf.params, tp) || mentionsParameter(t) {
			continue
		}
		inf.solution[tp] = t
	}
}

// isContextSensitiveFunction reports whether fn's type depends on its context:
// it has a parameter without a type, or reads the `this` its context gives it
// (tsc's hasContextSensitiveParameters).
func (c *Checker) isContextSensitiveFunction(fn parser.Expression) bool {
	return hasUnannotatedParams(fn) || c.readsOwnThis(fn)
}

// readsOwnThis reports whether fn, a function that is not an arrow function,
// uses `this` without declaring it.
func (c *Checker) readsOwnThis(fn parser.Expression) bool {
	if m, ok := fn.(*parser.MethodDefinition); ok {
		if m.Value == nil {
			return false
		}
		fn = m.Value
	}
	var body *parser.BlockStatement
	switch f := fn.(type) {
	case *parser.FunctionLiteral:
		if len(f.TypeParameters) > 0 {
			return false
		}
		body = f.Body
	case *parser.ShorthandMethod:
		body = f.Body
	default:
		return false
	}
	if params, _ := functionParameters(fn); body == nil || len(params) > 0 && params[0] != nil && params[0].IsThis {
		return false
	}
	reads, known := c.thisReaders[fn]
	if !known {
		reads = readsThis(body)
		if c.thisReaders == nil {
			c.thisReaders = map[parser.Expression]bool{}
		}
		c.thisReaders[fn] = reads
	}
	return reads
}
