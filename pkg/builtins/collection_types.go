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

// collectionConstructor is the constructor of the collection of, which makes
// it from an iterable of elements or an array of them:
//
//	new <K, V>(iterable?: Iterable<readonly [K, V]> | null): Map<K, V>
//	new <K, V>(entries?: readonly (readonly [K, V])[] | null): Map<K, V>
//
// required says that the iterable may not be left out (WeakMap, WeakSet), and
// defaults are those of the type parameters of the second signature.
func collectionConstructor(of *types.GenericType, required bool, defaults ...types.Type) *types.ObjectType {
	signature := func(name string, required bool, defaults []types.Type, list func(element types.Type) types.Type) *types.Signature {
		params := make([]*types.TypeParameter, len(of.TypeParameters))
		args := make([]types.Type, len(params))
		for i, p := range of.TypeParameters {
			params[i], args[i] = constrainedParam(p.Name, i, p.Constraint)
			if i < len(defaults) {
				params[i].Default = defaults[i]
			}
		}
		element := args[0]
		if len(args) == 2 {
			element = &types.ReadonlyType{InnerType: &types.TupleType{ElementTypes: args}}
		}
		param := list(element)
		if !required {
			param = types.NewUnionType(param, types.Null)
		}
		return generic(types.SigOptional([]types.Type{param}, types.NewInstantiatedType(of, args), []bool{!required}), []string{name}, params...)
	}
	iterable := signature("iterable", required, nil, func(element types.Type) types.Type {
		return types.NewInstantiatedType(types.IterableGeneric, []types.Type{element, types.Any, types.Any})
	})
	array := signature("values", false, defaults, func(element types.Type) types.Type {
		return &types.ReadonlyType{InnerType: &types.ArrayType{ElementType: element}}
	})
	return types.NewObjectType().WithConstructSignature(iterable).WithConstructSignature(array)
}

// anyInstance is an instance of g with any for its type parameters.
func anyInstance(g *types.GenericType) types.Type {
	args := make([]types.Type, len(g.TypeParameters))
	for i := range args {
		args[i] = types.Any
	}
	return types.NewInstantiatedType(g, args)
}

// targetConstructor is the constructor new <T>(name: param(T)): of<T>.
func targetConstructor(of *types.GenericType, name string, param func(t types.Type) types.Type) *types.ObjectType {
	p, t := constrainedParam("T", 0, of.TypeParameters[0].Constraint)
	return types.NewObjectType().WithConstructSignature(
		generic(types.Sig([]types.Type{param(t)}, types.NewInstantiatedType(of, []types.Type{t})), []string{name}, p))
}

// weakKey is the lib's WeakKey, what a weak collection can hold.
var weakKey = types.NewUnionType(types.NonPrimitive, types.Symbol)
