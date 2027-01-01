package checker

import (
	"github.com/nooga/paserati/pkg/parser"
	"github.com/nooga/paserati/pkg/types"
)

// A function without a return type annotation is contextually typed by the
// return type its own context asks for (tsc's getContextualReturnType), but
// not checked against it: whatever the function is assigned to is checked
// against the function's inferred type. This file finds that context for
// async functions, generators and functions called where they are written.

// contextualBodyReturn is the type that contextually types the returned
// values of a function whose contextual return type is rt: the awaited type
// for an async function, TReturn for a generator. nil when rt gives none.
// ofParameter reports that it is the constraint of a type parameter being
// inferred from the function, which then keeps its own type.
func (c *Checker) contextualBodyReturn(rt types.Type, async, generator bool) (t types.Type, ofParameter bool) {
	switch {
	case rt == nil:
		return nil, false
	case generator:
		rt = generatorContext(rt, async, 1)
		if rt != nil && async {
			rt = c.getAwaitedType(rt)
		}
	case async:
		rt = c.awaitedPromiseMembers(rt)
	}
	if tp, ok := rt.(*types.TypeParameterType); ok {
		if tp.Parameter == nil || tp.Parameter.Constraint == nil {
			return nil, false
		}
		rt, ofParameter = tp.Parameter.Constraint, true
	}
	if rt == nil || rt == types.Any || rt == types.Unknown || rt == types.Void {
		return nil, false
	}
	return rt, ofParameter
}

// awaitedPromiseMembers is what an async function whose contextual return
// type is rt returns a promise of: the awaited types of the promises among
// rt's members (`() => Promise<boolean> | string` types a returned value by
// boolean). nil when there are none.
func (c *Checker) awaitedPromiseMembers(rt types.Type) types.Type {
	members := []types.Type{rt}
	if u, ok := rt.(*types.UnionType); ok {
		members = u.Types
	}
	var awaited []types.Type
	for _, m := range members {
		if a := c.getAwaitedType(m); a != types.GetEffectiveType(m) {
			awaited = append(awaited, a)
		} else if _, open := m.(*types.TypeParameterType); open {
			awaited = append(awaited, m)
		}
	}
	if len(awaited) == 0 {
		return nil
	}
	return types.NewUnionType(awaited...)
}

// generatorContext is type argument i (yield, return, next) of the iteration
// type in rt a generator of the given kind can return. A union gives the
// union of what its members of that kind give, `Generator<A> |
// AsyncGenerator<B>` only B to an async generator.
func generatorContext(rt types.Type, async bool, i int) types.Type {
	if u, ok := rt.(*types.UnionType); ok {
		var parts []types.Type
		for _, m := range u.Types {
			if t := generatorContext(m, async, i); t != nil {
				parts = append(parts, t)
			}
		}
		if len(parts) == 0 {
			return nil
		}
		return types.NewUnionType(parts...)
	}
	name, args := generatorTypeArgs(rt)
	switch name {
	case "Generator", "Iterator", "Iterable", "IterableIterator", "IteratorObject":
		if async {
			return nil
		}
	case "AsyncGenerator", "AsyncIterator", "AsyncIterable", "AsyncIterableIterator", "AsyncIteratorObject":
		if !async {
			return nil
		}
	default:
		return nil
	}
	if i >= len(args) || args[i] == types.Any {
		return nil
	}
	return args[i]
}

// noteImmediateReturnContext passes the expected type of a call to the
// function it calls where it is written: `const p: Promise<"x"> = (async ()
// => "x")()` types the returned literal by Promise<"x">.
func (c *Checker) noteImmediateReturnContext(call *parser.CallExpression) {
	expected := c.returnContexts[call]
	if expected == nil || expected == types.Any || expected == types.Unknown || expected == types.Void {
		return
	}
	if _, ok := expected.(*types.TypeParameterType); ok {
		return
	}
	switch fn := call.Function.(type) {
	case *parser.ArrowFunctionLiteral:
		if fn.ReturnTypeAnnotation == nil {
			if c.immediateReturnContext == nil {
				c.immediateReturnContext = map[*parser.ArrowFunctionLiteral]types.Type{}
			}
			c.immediateReturnContext[fn] = expected
		}
	case *parser.FunctionLiteral:
		c.noteFunctionReturnContext(fn, expected, false)
	}
}

// noteFunctionReturnContext records rt as the contextual return type of a
// function expression about to be visited.
func (c *Checker) noteFunctionReturnContext(fn *parser.FunctionLiteral, rt types.Type, joined bool) {
	if rt == nil || len(fn.TypeParameters) > 0 {
		return
	}
	if c.functionLiteralReturnContext == nil {
		c.functionLiteralReturnContext = map[*parser.FunctionLiteral]returnContext{}
	}
	c.functionLiteralReturnContext[fn] = returnContext{rt, joined}
}

// returnContext is a contextual return type; joined says that it is made of
// those of several signatures (see ContextualType.Joined).
type returnContext struct {
	t      types.Type
	joined bool
}

// contextualYieldType is the type that contextually types the operand of a
// `yield`: the declared yield type, or else the contextual one.
func (c *Checker) contextualYieldType() types.Type {
	if t := c.declaredYieldType(); t != nil {
		return t
	}
	return generatorContext(c.currentGeneratorContext, c.inAsyncFunction, 0)
}

// keepYieldedLiteral widens a yielded literal the contextual yield type does
// not ask for, as a returned one is.
func (c *Checker) keepYieldedLiteral(t, context types.Type) types.Type {
	if lit, ok := t.(*types.LiteralType); ok && context != nil && !literalKeptByContext(lit, context) {
		return c.rel.GetWidenedType(lit)
	}
	return t
}

// joinedSignature is the function type a union gives a function expression as
// context (tsc's getContextualSignature): the one signature of each member
// that has any, when they take the same parameters, returning what any of them
// returns. nil when the members disagree, or when only one has a signature.
func joinedSignature(union *types.UnionType) types.Type {
	var joined *types.Signature
	var returns []types.Type
	for _, m := range union.Types {
		obj, ok := m.(*types.ObjectType)
		if !ok || len(obj.CallSigs()) == 0 {
			continue
		}
		sig := obj.CallSigs()[0]
		if len(obj.CallSigs()) != 1 || len(sig.TypeParameters) > 0 || sig.ReturnType == nil || sig.RestParameterType != nil {
			return nil
		}
		if joined == nil {
			joined = sig
		} else if !sameParameterTypes(joined, sig) {
			return nil
		}
		returns = append(returns, sig.ReturnType)
	}
	if len(returns) < 2 {
		return nil
	}
	cp := *joined
	cp.ReturnType = types.NewUnionType(returns...)
	return types.NewFunctionType(&cp)
}
