package checker

import (
	"maps"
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
	fixed    map[*types.TypeParameter]types.Type // the part of solution no later argument changes
	returned map[string]types.Type               // what the type the call is expected to have implies
}

// visitInferredArgument checks an argument of a call of sig, for an optional
// parameter or not, whose type parameters are still being inferred. It adds to fixed the type parameters
// that the parameters of a context-sensitive function in it fix, and returns
// the type the argument was checked against.
func (c *Checker) visitInferredArgument(arg parser.Expression, paramType types.Type, sig *types.Signature, fixed map[*types.TypeParameter]types.Type, returned map[string]types.Type, optional bool) types.Type {
	inf := &argInference{params: sig.TypeParameters, solution: maps.Clone(fixed), fixed: fixed, returned: returned}
	if lit, ok := arg.(*parser.ObjectLiteral); ok {
		c.literalCtx = literalContext{node: lit, inference: inf}
	} else {
		paramType = c.argumentContext(inf, arg, paramType)
	}
	outer := c.inferringParams
	c.inferringParams = append(slices.Clip(outer), sig.TypeParameters...)
	c.visitWithContext(arg, &ContextualType{ExpectedType: paramType, IsContextual: true, Optional: optional, OfParameter: isArrayLiteralNode(arg)})
	c.inferringParams = outer
	return paramType
}

// inferred is the contextual type t with what inf has inferred.
func (c *Checker) inferred(inf *argInference, t types.Type) types.Type {
	if inf == nil || t == nil || len(inf.solution) == 0 || !types.MentionsAnyTypeParameter(t, inf.solution) {
		return t
	}
	sig := c.substituteTypeParameters(&types.Signature{ParameterTypes: []types.Type{t}}, inf.solution)
	return sig.ParameterTypes[0]
}

// argumentContext is the contextual type of arg, an argument or a member of
// one, whose declared type is t. A context-sensitive function whose type is
// still to be computed from type parameters of the call (fastify's `hook: Fn
// extends AsyncFunction ? AsyncHook : Hook`) is typed by what it comes to with
// what is inferred so far and the parameters' defaults, which fixes none of
// them (tsc's instantiateContextualType).
func (c *Checker) argumentContext(inf *argInference, arg parser.Expression, t types.Type) types.Type {
	c.fixParameters(inf, arg, t)
	t = c.inferred(inf, t)
	if inf == nil || t == nil || !c.isContextSensitiveFunction(arg) {
		return t
	}
	switch tt := types.RemoveNullUndefined(t).(type) {
	case *types.ObjectType:
		return t
	case *types.TypeParameterType:
		if tt.Parameter == nil || tt.Parameter.Default == nil {
			return t
		}
	}
	if !mentionsOneOf(t, inf.params) {
		return t
	}
	open := &argInference{params: inf.params, solution: maps.Clone(inf.solution)}
	if open.solution == nil {
		open.solution = map[*types.TypeParameter]types.Type{}
	}
	sig := &types.Signature{TypeParameters: inf.params, ParameterTypes: []types.Type{t}}
	c.applyTypeParameterDefaults(sig, open.solution)
	c.applyTypeParameterConstraints(sig, []parser.Expression{nil}, open.solution)
	return c.inferred(open, t)
}

// fixParameters fixes the type parameters that the parameters of fn, a
// context-sensitive function of contextual type t, mention and nothing has
// inferred to what the call's expected type implies, their defaults or their
// constraints, as tsc does when it assigns fn's parameters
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
	c.inferFromAnnotations(inf, fn, sig)
	params := &types.Signature{ParameterTypes: unannotatedOf(fn, &types.Signature{ParameterTypes: sig.ParameterTypes}), RestParameterType: sig.RestParameterType}
	mentioned := &types.ObjectType{CallSignatures: []*types.Signature{params}}
	for _, tp := range inf.params {
		t, known := inf.solution[tp]
		rest := sig.RestParameterType // `...args: Args` is inferred from fn's own parameters
		if param, ok := rest.(*types.TypeParameterType); !known && ok && param.Parameter == tp && tp.Default == nil {
			continue
		}
		if !known && tp.Default == nil && tp.Constraint == nil || !types.MentionsAnyTypeParameter(mentioned, map[*types.TypeParameter]types.Type{tp: nil}) {
			continue
		}
		if known {
			if inf.fixed != nil {
				inf.fixed[tp] = t
			}
			continue
		}
		if inf.solution == nil {
			inf.solution = map[*types.TypeParameter]types.Type{}
		}
		if returned := inf.returned[tp.Name]; returned != nil {
			inf.solution[tp] = returned
		} else if tp.Default != nil {
			c.applyTypeParameterDefaults(&types.Signature{TypeParameters: []*types.TypeParameter{tp}}, inf.solution)
		} else if constraint := c.instantiatedConstraint(tp, inf.solution); constraint != nil && !mentionsOneOf(constraint, inf.params) {
			inf.solution[tp] = constraint
		}
		if t, ok := inf.solution[tp]; ok && inf.fixed != nil {
			inf.fixed[tp] = t
		}
	}
}

// inferFromAnnotations infers from the parameters of fn that have a type
// written, for the others to be typed by (tsc's
// inferFromAnnotatedParametersAndReturn): fastify's `setErrorHandler<TError>`
// given `(err: FastifyError, req, reply) => ...`. sig is fn's contextual type.
func (c *Checker) inferFromAnnotations(inf *argInference, fn parser.Expression, sig *types.Signature) {
	params, _ := functionParameters(fn)
	context := &types.Signature{}
	var written []types.Type
	c.speculate(func() {
		i := 0
		for _, p := range params {
			if p == nil || p.IsThis {
				continue
			}
			if p.TypeAnnotation != nil && i < len(sig.ParameterTypes) && mentionsOneOf(sig.ParameterTypes[i], inf.params) {
				if t := c.resolveTypeAnnotation(p.TypeAnnotation); t != nil {
					if p.Optional {
						t = types.NewUnionType(t, types.Undefined)
					}
					written = append(written, t)
					context.ParameterTypes = append(context.ParameterTypes, sig.ParameterTypes[i])
				}
			}
			i++
		}
	})
	if len(written) == 0 {
		return
	}
	found := c.solveTypeParameterConstraints(c.collectTypeParameterConstraints(context, written))
	for tp := range found {
		if _, known := inf.solution[tp]; known || !slices.Contains(inf.params, tp) {
			delete(found, tp)
		}
	}
	c.fallBackToConstraints(found)
	if inf.solution == nil {
		inf.solution = map[*types.TypeParameter]types.Type{}
	}
	maps.Copy(inf.solution, found)
}

// annotatedContext is context, the contextual type of the i-th argument of a
// call of sig in which a type parameter with a primitive constraint is that
// constraint, with the types the argument's own annotations give instead.
func (c *Checker) annotatedContext(arg parser.Expression, sig *types.Signature, i int, fixed map[*types.TypeParameter]types.Type, context types.Type) types.Type {
	obj, ok := types.RemoveNullUndefined(sig.ParameterTypes[i]).(*types.ObjectType)
	if !ok || len(obj.CallSigs()) != 1 || !c.isContextSensitiveFunction(arg) {
		return context
	}
	inf := &argInference{params: sig.TypeParameters, solution: maps.Clone(fixed)}
	c.inferFromAnnotations(inf, arg, obj.CallSigs()[0])
	if len(inf.solution) == len(fixed) {
		return context
	}
	for tp, constraint := range constrainedTypeParams(sig.TypeParameters) {
		if _, known := inf.solution[tp]; !known {
			inf.solution[tp] = constraint
		}
	}
	return c.inferred(inf, sig.ParameterTypes[i])
}

// annotatedCallbackInferences are the types that the function arguments of a
// call of sig give type parameters the other arguments were already inferred
// for, where they are wider: `fold((acc: string[], x) => acc, [])` infers
// string[], not never[]. Only a parameter that no unannotated parameter of a
// callback takes its type from can still change (tsc fixes the others).
func (c *Checker) annotatedCallbackInferences(sig *types.Signature, args []parser.Expression, argTypes []types.Type, solved map[*types.TypeParameter]types.Type) map[*types.TypeParameter]types.Type {
	callbacks := &types.Signature{}
	var got []types.Type
	var taken []types.Type
	for i, arg := range args {
		if i >= len(argTypes) || i >= len(sig.ParameterTypes) || !c.isLikelyFunctionArgument(arg, sig.ParameterTypes[i]) {
			continue
		}
		obj, ok := types.RemoveNullUndefined(sig.ParameterTypes[i]).(*types.ObjectType)
		if params, _ := functionParameters(arg); !ok || len(obj.CallSigs()) != 1 || len(params) == 0 {
			return nil
		}
		taken = append(taken, unannotatedOf(arg, obj.CallSigs()[0])...)
		callbacks.ParameterTypes = append(callbacks.ParameterTypes, sig.ParameterTypes[i])
		got = append(got, argTypes[i])
	}
	if len(got) == 0 {
		return nil
	}
	mentioned := &types.ObjectType{CallSignatures: []*types.Signature{{ParameterTypes: taken}}}
	var wider map[*types.TypeParameter]types.Type
	var constraints []TypeParameterConstraint
	for tp, t := range solved {
		if types.MentionsAnyTypeParameter(mentioned, map[*types.TypeParameter]types.Type{tp: nil}) {
			continue
		}
		if wider == nil {
			constraints = c.collectTypeParameterConstraints(callbacks, got)
			wider = c.solveTypeParameterConstraints(constraints)
		}
		if isRestCandidate(constraints, tp) && !c.rel.IsAssignable(t, wider[tp]) {
			continue // see preferRestCandidates
		}
		if w, ok := wider[tp]; ok && (mentionsParameter(w) || !c.rel.IsAssignable(t, w) || c.rel.IsAssignable(w, t)) {
			delete(wider, tp)
		}
	}
	for tp := range wider {
		if _, ok := solved[tp]; !ok || types.MentionsAnyTypeParameter(mentioned, map[*types.TypeParameter]types.Type{tp: nil}) {
			delete(wider, tp)
		}
	}
	return wider
}

// unannotatedOf are the types of context, the contextual signature of fn, that
// a parameter of fn without a type takes.
func unannotatedOf(fn parser.Expression, context *types.Signature) []types.Type {
	params, rest := functionParameters(fn)
	var taken []types.Type
	i := 0
	for _, p := range params {
		if p == nil || p.IsThis {
			continue
		}
		if p.TypeAnnotation == nil {
			if i < len(context.ParameterTypes) {
				taken = append(taken, context.ParameterTypes[i])
			} else if context.RestParameterType != nil {
				taken = append(taken, context.RestParameterType)
			}
		}
		i++
	}
	if rest != nil && rest.TypeAnnotation == nil && context.RestParameterType != nil {
		taken = append(taken, context.RestParameterType)
	}
	return taken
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
