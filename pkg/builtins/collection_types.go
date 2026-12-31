package builtins

import "github.com/nooga/paserati/pkg/types"

// defineChaining makes body the body of a generic interface with the method
// name(...params): this, as Map's set and Set's add are in the lib: on a
// subclass it returns the subclass.
func defineChaining(body *types.ObjectType, name string, params ...types.Type) {
	body.IsInterface = true
	body.SetInterfaceProperty(name, types.NewSimpleFunction(params, types.ThisParameter(body)), true, true)
}

// makeReadonlySetLike is what the set operations take (lib.esnext.collection):
//
//	interface ReadonlySetLike<T> { keys(): Iterator<T>; has(value: T): boolean; readonly size: number }
func makeReadonlySetLike(ctx *TypeContext) *types.GenericType {
	p, t := typeParam("T", 0, nil)
	iterator := types.NewInstantiatedType(types.IteratorGeneric, []types.Type{t, types.Any, types.Any})
	body := types.NewObjectType().
		WithProperty("keys", types.NewSimpleFunction(nil, iterator)).
		WithProperty("has", types.NewSimpleFunction([]types.Type{t}, types.Boolean)).
		WithProperty("size", types.Number)
	body.Materialize()
	body.ReadOnlyProperties = map[string]bool{"size": true}
	body.IsInterface = true
	body.GenericName, body.GenericArgs = "ReadonlySetLike", []types.Type{t}
	return types.NewGenericType("ReadonlySetLike", []*types.TypeParameter{p}, body)
}

// addSetOperations gives body, whose elements are of, the methods
//
//	union<U>(other: ReadonlySetLike<U>): Set<T | U>, ...
func addSetOperations(body *types.ObjectType, set, setLike *types.GenericType, of types.Type) {
	operation := func(result func(u types.Type) types.Type) types.Type {
		p, u := typeParam("U", 0, nil)
		return types.NewFunctionType(generic(types.Sig(
			[]types.Type{types.NewInstantiatedType(setLike, []types.Type{u})},
			types.NewInstantiatedType(set, []types.Type{result(u)})), []string{"other"}, p))
	}
	either := func(u types.Type) types.Type { return types.NewUnionType(of, u) }
	both := func(u types.Type) types.Type { return types.NewIntersectionType(of, u) }
	body.WithProperty("union", operation(either)).
		WithProperty("intersection", operation(both)).
		WithProperty("difference", operation(func(types.Type) types.Type { return of })).
		WithProperty("symmetricDifference", operation(either))
	for _, name := range []string{"isSubsetOf", "isSupersetOf", "isDisjointFrom"} {
		body.WithProperty(name, types.NewSimpleFunction(
			[]types.Type{types.NewInstantiatedType(setLike, []types.Type{types.Unknown})}, types.Boolean))
	}
}

// groupBy is <K extends key, T>(items: Iterable<T>, keySelector: (item: T,
// index: number) => K) => result(K, T).
func groupBy(key types.Type, result func(k, t types.Type) types.Type) types.Type {
	keyP, k := constrainedParam("K", 0, key)
	itemP, t := typeParam("T", 1, nil)
	iterable := types.NewInstantiatedType(types.IterableGeneric, []types.Type{t, types.Any, types.Any})
	selector := types.NewFunctionType(&types.Signature{
		ParameterNames: []string{"item", "index"},
		ParameterTypes: []types.Type{t, types.Number},
		ReturnType:     k,
	})
	return types.NewFunctionType(generic(types.Sig([]types.Type{iterable, selector}, result(k, t)),
		[]string{"items", "keySelector"}, keyP, itemP))
}
