package checker

import "github.com/nooga/paserati/pkg/types"

// pairReferences pairs the members of param and arg that are instances of one
// generic type, IteratorYieldResult<T> with IteratorYieldResult<number>, and
// returns the unions of what is left on each side, nil for nothing (tsc's
// inferFromMatchingTypes with isTypeCloselyMatchedBy).
func pairReferences(param *types.UnionType, arg types.Type) (paired [][2]types.Type, restParam, restArg types.Type) {
	args := unionMembers(arg)
	argLeft := make([]bool, len(args))
	for i := range args {
		argLeft[i] = true
	}
	var params []types.Type
	for _, p := range param.Types {
		matched := false
		if g := genericOf(p); g != nil {
			for i, a := range args {
				if genericOf(a) == g {
					paired = append(paired, [2]types.Type{p, a})
					matched, argLeft[i] = true, false
				}
			}
		}
		if !matched {
			params = append(params, p)
		}
	}
	var left []types.Type
	for i, a := range args {
		if argLeft[i] {
			left = append(left, a)
		}
	}
	if len(params) > 0 {
		restParam = types.NewUnionType(params...)
	}
	if len(left) > 0 {
		restArg = types.NewUnionType(left...)
	}
	return paired, restParam, restArg
}

// genericOf is the generic type t is an instance of, or nil.
func genericOf(t types.Type) *types.GenericType {
	switch tt := t.(type) {
	case *types.InstantiatedType:
		return tt.Generic
	case *types.ObjectType:
		return tt.Instantiates
	}
	return nil
}

// inferFromElements infers from arg, an array, tuple or string with elements
// of type element, to the object type param, through the members of arg's
// apparent type: ArrayLike<T> through its index signature, Iterable<T>
// through [Symbol.iterator].
func (c *Checker) inferFromElements(param *types.ObjectType, arg, element types.Type, seen map[constraintTypePair]bool) []TypeParameterConstraint {
	var constraints []TypeParameterConstraint
	for _, sig := range param.IndexSigs() {
		if sig != nil && sig.KeyType == types.Number && sig.ValueType != nil {
			constraints = append(constraints, c.collectConstraintsFromTypeSeen(sig.ValueType, element, seen)...)
		}
	}
	proto := "array"
	if c.rel.GetWidenedType(arg) == types.String {
		proto = "string"
	}
	for _, name := range types.SortedPropertyNames(param.Props()) {
		method := c.env.GetPrimitivePrototypeMethodType(proto, name)
		if method == nil {
			continue
		}
		if method = types.ElementMethod(method, element); method != nil {
			constraints = append(constraints, c.collectConstraintsFromTypeSeen(param.Props()[name], method, seen)...)
		}
	}
	return constraints
}
