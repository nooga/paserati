package checker

import (
	"slices"

	"github.com/nooga/paserati/pkg/types"
)

// strictBindCallApplyType types fn.bind, fn.call and fn.apply by fn's
// signature, as tsc's CallableFunction and NewableFunction do under
// strictBindCallApply: call takes the receiver and then fn's parameters, apply
// the receiver and a tuple of them, and bind the receiver and any number of
// leading ones. Only a single non-generic signature is modelled; anything else
// keeps Function's methods, except that bind with nothing but a receiver
// returns fn itself.
func (c *Checker) strictBindCallApplyType(fn *types.ObjectType, name string) types.Type {
	if !c.strictBindCallApply || (name != "bind" && name != "call" && name != "apply") {
		return nil
	}
	constructs := len(fn.CallSigs()) == 0
	sigs := fn.CallSigs()
	if constructs {
		sigs = fn.ConstructSigs()
		if name != "bind" {
			return nil
		}
	}
	if len(sigs) == 0 {
		return nil
	}
	sig := sigs[0].WithExpandedRest()
	if len(sigs) != 1 || len(sig.TypeParameters) > 0 || !hasPlainRest(sig) {
		if name != "bind" || slices.ContainsFunc(sigs, func(s *types.Signature) bool { return s.ThisType != nil }) {
			return nil
		}
		return types.NewOverloadedFunctionType([]*types.Signature{
			{ParameterNames: []string{"thisArg"}, ParameterTypes: []types.Type{types.Any}, ReturnType: fn},
			{
				ParameterNames: []string{"thisArg", "args"}, ParameterTypes: []types.Type{types.Any}, ReturnType: types.Any,
				IsVariadic: true, RestParameterType: &types.ArrayType{ElementType: types.Any},
			},
		})
	}
	thisType := sig.ThisType
	if thisType == nil || constructs {
		thisType = types.Any
	}
	ret := sig.ReturnType
	if ret == nil {
		ret = types.Any
	}
	params := sig.ParameterTypes
	optional := make([]bool, len(params))
	copy(optional, sig.OptionalParams)
	thisType, typeParams := receiverParameter(thisType)
	switch name {
	case "call":
		return types.NewFunctionType(&types.Signature{
			TypeParameters:    typeParams,
			ParameterNames:    append([]string{"thisArg"}, sig.ParameterNames...),
			ParameterTypes:    append([]types.Type{thisType}, params...),
			OptionalParams:    append([]bool{false}, optional...),
			RestParameterType: sig.RestParameterType,
			IsVariadic:        sig.IsVariadic,
			ReturnType:        ret,
		})
	case "bind":
		return boundFunction(fn, sig, thisType, typeParams, ret, optional, constructs)
	}
	tuple := &types.TupleType{ElementTypes: slices.Clone(params), OptionalElements: optional}
	if r, ok := sig.RestParameterType.(*types.ArrayType); ok {
		tuple.RestElementType = r.ElementType
	}
	return types.NewFunctionType(&types.Signature{
		TypeParameters: typeParams,
		ParameterNames: []string{"thisArg", "args"},
		ParameterTypes: []types.Type{thisType, tuple},
		OptionalParams: []bool{false, !slices.Contains(optional, false)},
		ReturnType:     ret,
	})
}

// receiverParameter is the type of the thisArg parameter of a method whose
// function declares `this: t`. An object literal passed for it may have more
// members than t: it is inferred, `<T extends t>(thisArg: T)`.
func receiverParameter(t types.Type) (types.Type, []*types.TypeParameter) {
	if _, ok := t.(*types.ObjectType); !ok {
		return t, nil
	}
	receiver := &types.TypeParameter{Name: "T", Constraint: t}
	return &types.TypeParameterType{Parameter: receiver}, []*types.TypeParameter{receiver}
}

// boundFunction is the type of fn.bind, where sig is fn's signature: an
// overload for each number of leading arguments.
func boundFunction(fn *types.ObjectType, sig *types.Signature, thisType types.Type, typeParams []*types.TypeParameter, ret types.Type, optional []bool, constructs bool) types.Type {
	params := sig.ParameterTypes
	names := sig.ParameterNames
	// rest is fn without its `this` and its first n parameters.
	rest := func(n int) types.Type {
		left := &types.Signature{
			ParameterTypes:    slices.Clone(params[n:]),
			OptionalParams:    slices.Clone(optional[n:]),
			RestParameterType: sig.RestParameterType,
			IsVariadic:        sig.IsVariadic,
			ReturnType:        ret,
		}
		if len(names) >= len(params) {
			left.ParameterNames = slices.Clone(names[n:])
		}
		if constructs {
			return types.NewConstructorType(left)
		}
		return types.NewFunctionType(left)
	}
	unbound := types.Type(fn)
	if sig.ThisType != nil && !constructs {
		unbound = rest(0)
	}
	receiver := &types.Signature{
		TypeParameters: typeParams, ParameterNames: []string{"thisArg"}, ParameterTypes: []types.Type{thisType}, ReturnType: unbound,
	}
	overloads := []*types.Signature{receiver}
	bound := func(n int) *types.Signature {
		s := &types.Signature{
			TypeParameters: typeParams,
			ParameterNames: []string{"thisArg"},
			ParameterTypes: append([]types.Type{thisType}, params[:n]...),
			ReturnType:     rest(n),
		}
		if len(names) >= n {
			s.ParameterNames = append(s.ParameterNames, names[:n]...)
		}
		return s
	}
	// The overload with leading arguments accepts none of them too.
	for n := 0; n <= len(params); n++ {
		overloads = append(overloads, bound(n))
	}
	if sig.RestParameterType != nil {
		s := bound(len(params))
		s.RestParameterType, s.IsVariadic = sig.RestParameterType, true
		overloads = append(overloads, s)
	}
	return types.NewOverloadedFunctionType(overloads)
}

// hasPlainRest reports whether sig has no rest parameter or one of an array
// type; a generic one (`...args: A`) is not modelled.
func hasPlainRest(sig *types.Signature) bool {
	if sig.RestParameterType == nil {
		return !sig.IsVariadic
	}
	_, isArray := sig.RestParameterType.(*types.ArrayType)
	return isArray
}
