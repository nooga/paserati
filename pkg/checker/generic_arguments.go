package checker

import (
	"maps"
	"slices"
	"strconv"

	"github.com/nooga/paserati/pkg/types"
)

// soleGenericSignature is the signature of a type that is one generic
// function (`<T>(x: T) => T[]`) and nothing else, or nil.
func soleGenericSignature(t types.Type) *types.Signature {
	fn, ok := t.(*types.ObjectType)
	if !ok || len(fn.CallSigs()) != 1 || len(fn.ConstructSigs()) > 0 || len(fn.Props()) > 0 {
		return nil
	}
	if sig := fn.CallSigs()[0]; len(sig.TypeParameters) > 0 {
		return sig
	}
	return nil
}

// instantiateGenericArgument is the generic function arg as a parameter of
// type param takes it, its type parameters inferred from the parameters of the
// function param stands for (tsc's
// instantiateTypeWithSingleGenericCallSignature): `xs.map(wrap)` with
// `wrap<T>(x: T): T[]` calls a `(x: number) => number[]`. ok is false when arg
// is no such function, or param's parameters still wait for the type
// parameters own of the call.
func (c *Checker) instantiateGenericArgument(arg, param types.Type, own []*types.TypeParameter) (t types.Type, ok bool) {
	sig := soleGenericSignature(arg)
	if sig == nil || param == nil {
		return arg, false
	}
	fn, isFn := types.RemoveNullishTypes(param).(*types.ObjectType)
	if !isFn || len(fn.CallSigs()) != 1 || len(fn.CallSigs()[0].TypeParameters) > 0 {
		return arg, false
	}
	context := *withTupleRestExpanded(fn.CallSigs()[0])
	context.ReturnType = nil // waits for what sig returns
	for _, p := range context.ParameterTypes {
		if mentionsOneOf(p, own) {
			return arg, false
		}
	}
	if context.RestParameterType != nil && mentionsOneOf(context.RestParameterType, own) {
		return arg, false
	}
	return types.NewFunctionType(c.rel.InstantiateSignatureInContextOf(sig, &context)), true
}

// inferFromGenericArguments replaces the generic functions among the arguments
// of a call of sig, in order, by what they are in the context of what the
// other arguments and those before them infer. phase1 holds the types to infer
// from, args those the arguments keep, and fromReturn what the type expected of
// the call says, by name, which counts where nothing else is inferred. It
// returns the constraints the arguments give and their solution. One that
// follows an argument still to be checked (nil) is left for
// inferFromLateGenericArguments.
func (c *Checker) inferFromGenericArguments(sig *types.Signature, args, phase1 []types.Type, fromReturn map[string]types.Type) ([]TypeParameterConstraint, map[*types.TypeParameter]types.Type) {
	var waiting []int
	for i, arg := range args {
		if arg != nil && phase1[i] != nil && soleGenericSignature(arg) != nil {
			waiting = append(waiting, i)
			phase1[i] = nil
		}
	}
	constraints := c.collectTypeParameterConstraintsPhase1(sig, phase1)
	solution := c.solveTypeParameterConstraints(constraints)
	paramsOnly := *sig
	paramsOnly.ReturnType = nil
	for _, i := range waiting {
		if slices.Contains(args[:i], nil) {
			continue
		}
		in, known := &paramsOnly, maps.Clone(solution)
		for _, tp := range sig.TypeParameters {
			if t, ok := fromReturn[tp.Name]; ok && known[tp] == nil {
				known[tp] = t
			}
		}
		if len(known) > 0 {
			in = c.substituteTypeParameters(&paramsOnly, known)
		}
		if t, ok := c.instantiateGenericArgument(args[i], parameterTypeAt(in, i), sig.TypeParameters); ok {
			args[i] = t
		} else if t, ok := c.carryTypeParameters(sig, args[i], parameterTypeAt(in, i)); ok {
			args[i] = t
		}
		phase1[i] = args[i]
		constraints = c.collectTypeParameterConstraintsPhase1(sig, phase1)
		solution = c.solveTypeParameterConstraints(constraints)
	}
	return constraints, solution
}

// inferFromLateGenericArguments does what inferFromGenericArguments left, once
// every argument has its type: in `pipe(x => [x], wrap)` wrap takes what the
// arrow returns.
func (c *Checker) inferFromLateGenericArguments(sig *types.Signature, args []types.Type, fromReturn map[string]types.Type) {
	if slices.ContainsFunc(args, func(t types.Type) bool { return soleGenericSignature(t) != nil }) {
		c.inferFromGenericArguments(sig, args, slices.Clone(args), fromReturn)
	}
}

// withoutInferred drops from constraints, collected from sig with solution
// already in place, those on type parameters that came with solution: the
// type parameters of the function around the call (`T` in `all([x, 1])` with
// `x: T`) are types like any other there, and nothing is inferred for them.
func withoutInferred(sig *types.Signature, solution map[*types.TypeParameter]types.Type, constraints []TypeParameterConstraint) []TypeParameterConstraint {
	return slices.DeleteFunc(constraints, func(constraint TypeParameterConstraint) bool {
		tp := constraint.TypeParameter
		if _, solved := solution[tp]; solved || slices.Contains(sig.TypeParameters, tp) {
			return false
		}
		for _, t := range solution {
			if types.MentionsAnyTypeParameter(t, map[*types.TypeParameter]types.Type{tp: nil}) {
				return true
			}
		}
		return false
	})
}

// carryTypeParameters is the generic function arg without its type parameters,
// which become those of the function that a call of sig returns: `memoize(first)`
// with `first<T>(xs: T[]): T` is a `<T>(xs: T[]) => T` for `memoize<A extends
// unknown[], R>(fn: (...args: A) => R): (...args: A) => R` (tsc's
// inferredTypeParameters). ok is false when sig returns no function that can
// have them, or param is not a function of what is still to be inferred.
func (c *Checker) carryTypeParameters(sig *types.Signature, arg, param types.Type) (t types.Type, ok bool) {
	generic := soleGenericSignature(arg)
	if generic == nil || !isPlainFunction(sig.ReturnType) || !isPlainFunction(types.RemoveNullishTypes(param)) {
		return arg, false
	}
	own := *generic
	own.TypeParameters = nil
	// Type parameters are replaced by name, so one of a name that means
	// something else here gets another.
	fresh := make(map[*types.TypeParameter]types.Type, len(generic.TypeParameters))
	var carried []*types.TypeParameter
	for _, tp := range generic.TypeParameters {
		renamed := *tp
		for n := 1; c.typeParameterNameTaken(sig, renamed.Name, carried); n++ {
			renamed.Name = tp.Name + strconv.Itoa(n)
		}
		carried = append(carried, &renamed)
		fresh[tp] = &types.TypeParameterType{Parameter: &renamed}
	}
	for _, tp := range carried {
		if tp.Constraint != nil {
			in := &types.Signature{ParameterTypes: []types.Type{tp.Constraint}}
			tp.Constraint = c.substituteTypeParameters(in, fresh).ParameterTypes[0]
		}
	}
	c.carriedTypeParams = append(c.carriedTypeParams, carried...)
	return types.NewFunctionType(c.substituteTypeParameters(&own, fresh)), true
}

// isCarried reports whether t is one of the type parameters the call being
// inferred leaves open.
func (c *Checker) isCarried(t types.Type) bool {
	tp, ok := t.(*types.TypeParameterType)
	return ok && slices.Contains(c.carriedTypeParams, tp.Parameter)
}

func (c *Checker) typeParameterNameTaken(sig *types.Signature, name string, others []*types.TypeParameter) bool {
	named := func(tp *types.TypeParameter) bool { return tp.Name == name }
	return c.env.IsTypeParameterInScope(name) || slices.ContainsFunc(sig.TypeParameters, named) ||
		slices.ContainsFunc(others, named) || slices.ContainsFunc(c.carriedTypeParams, named)
}

// isPlainFunction reports whether t is a function with one signature that is
// not generic, and nothing else.
func isPlainFunction(t types.Type) bool {
	fn, ok := t.(*types.ObjectType)
	return ok && len(fn.CallSigs()) == 1 && len(fn.ConstructSigs()) == 0 && len(fn.Props()) == 0 &&
		len(fn.CallSigs()[0].TypeParameters) == 0
}

// withCarriedTypeParams is sig with carried, the type parameters its inference
// left open, declared by the function it returns.
func withCarriedTypeParams(sig *types.Signature, carried []*types.TypeParameter) *types.Signature {
	if sig == nil || len(carried) == 0 || !isPlainFunction(sig.ReturnType) {
		return sig
	}
	returned := *sig.ReturnType.(*types.ObjectType).CallSigs()[0]
	returned.TypeParameters = carried
	out := *sig
	out.ReturnType = types.NewFunctionType(withTupleRestExpanded(&returned))
	return &out
}
