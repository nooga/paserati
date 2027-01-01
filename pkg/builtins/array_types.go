package builtins

import (
	"github.com/nooga/paserati/pkg/types"
	"github.com/nooga/paserati/pkg/vm"
)

var (
	concatArrayGeneric = makeConcatArray()
	flatArrayGeneric   = makeFlatArray()
)

// makeConcatArray is what Array's concat takes:
//
//	interface ConcatArray<T> { readonly length: number; readonly [n: number]: T;
//	  join(separator?: string): string; slice(start?: number, end?: number): T[] }
func makeConcatArray() *types.GenericType {
	g := makeArrayLike("ConcatArray")
	body := g.Body.(*types.ObjectType)
	body.WithProperty("join", types.NewOptionalFunction([]types.Type{types.String}, types.String, []bool{true})).
		WithProperty("slice", types.NewOptionalFunction([]types.Type{types.Number, types.Number}, arrayOf(body.GenericArgs[0]), []bool{true, true}))
	return g
}

// maxFlatDepth is the greatest depth FlatArray counts down from.
const maxFlatDepth = 20

// makeFlatArray is
//
//	type FlatArray<Arr, Depth extends number> = {
//	  done: Arr;
//	  recur: Arr extends ReadonlyArray<infer InnerArr>
//	    ? FlatArray<InnerArr, [-1, 0, 1, ..., 20][Depth]> : Arr;
//	}[Depth extends -1 ? "done" : "recur"]
func makeFlatArray() *types.GenericType {
	arrP, arr := typeParam("Arr", 0, nil)
	depthP, depth := constrainedParam("Depth", 1, types.Number)
	g := types.NewGenericType("FlatArray", []*types.TypeParameter{arrP, depthP}, nil)
	oneLess := make([]types.Type, maxFlatDepth+2)
	for i := range oneLess {
		oneLess[i] = &types.LiteralType{Value: vm.Number(float64(i - 1))}
	}
	inner := &types.InferType{TypeParameter: "InnerArr"}
	members := types.NewObjectType().
		WithProperty("done", arr).
		WithProperty("recur", &types.ConditionalType{
			CheckType:   arr,
			ExtendsType: &types.ReadonlyType{InnerType: arrayOf(inner)},
			TrueType: &types.GenericTypeAliasForwardReference{
				AliasName: "FlatArray",
				TypeArguments: []types.Type{inner,
					&types.IndexedAccessType{ObjectType: &types.TupleType{ElementTypes: oneLess}, IndexType: depth}},
				Scope: func(string) (types.Type, bool) { return g, true },
			},
			FalseType: arr,
		})
	g.Body = &types.IndexedAccessType{ObjectType: members, IndexType: &types.ConditionalType{
		CheckType:   depth,
		ExtendsType: &types.LiteralType{Value: vm.Number(-1)},
		TrueType:    &types.LiteralType{Value: vm.NewString("done")},
		FalseType:   &types.LiteralType{Value: vm.NewString("recur")},
	}}
	return g
}

// concatType is the type of concat on an array of t:
//
//	(...items: ConcatArray<T>[]): T[]
//	(...items: (T | ConcatArray<T>)[]): T[]
func concatType(t types.Type) *types.ObjectType {
	list := types.NewInstantiatedType(concatArrayGeneric, []types.Type{t})
	return types.NewOverloadedFunctionType([]*types.Signature{
		generic(types.SigVariadic(nil, arrayOf(t), arrayOf(list)), []string{"items"}),
		generic(types.SigVariadic(nil, arrayOf(t), arrayOf(types.NewUnionType(t, list))), []string{"items"}),
	})
}

// flatType is <A, D extends number = 1>(this: A, depth?: D): FlatArray<A, D>[].
func flatType() *types.ObjectType {
	aP, a := typeParam("A", 0, nil)
	dP, d := constrainedParam("D", 1, types.Number)
	dP.Default = &types.LiteralType{Value: vm.Number(1)}
	sig := types.SigOptional([]types.Type{d},
		arrayOf(types.InstantiateAlias(flatArrayGeneric, a, d)), []bool{true})
	sig.ThisType = a
	return types.NewFunctionType(generic(sig, []string{"depth"}, aP, dP))
}

// flatMapType is the type of flatMap on an array of t:
//
//	<U, This = undefined>(callback: (this: This, value: T, index: number,
//	  array: T[]) => U | ReadonlyArray<U>, thisArg?: This): U[]
func flatMapType(t types.Type) *types.ObjectType {
	uP, u := typeParam("U", 0, nil)
	thisP, this := typeParam("This", 1, types.Undefined)
	callback := generic(types.Sig([]types.Type{t, types.Number, arrayOf(t)},
		types.NewUnionType(u, &types.ReadonlyType{InnerType: arrayOf(u)})), []string{"value", "index", "array"})
	callback.ThisType = this
	return types.NewFunctionType(generic(
		types.SigOptional([]types.Type{types.NewFunctionType(callback), this}, arrayOf(u), []bool{false, true}),
		[]string{"callback", "thisArg"}, uP, thisP))
}

// fromType is the type of Array.from:
//
//	<T>(arrayLike: ArrayLike<T>): T[]
//	<T, U>(arrayLike: ArrayLike<T>, mapfn: (v: T, k: number) => U, thisArg?: any): U[]
//	<T>(iterable: Iterable<T> | ArrayLike<T>): T[]
//	<T, U>(iterable: Iterable<T> | ArrayLike<T>, mapfn: (v: T, k: number) => U, thisArg?: any): U[]
func fromType() *types.ObjectType {
	either := func(t types.Type) types.Type { return types.NewUnionType(iterableOf(t), arrayLikeOf(t)) }
	var sigs []*types.Signature
	for _, source := range []struct {
		name string
		of   func(types.Type) types.Type
	}{{"arrayLike", arrayLikeOf}, {"iterable", either}} {
		oneP, one := typeParam("T", 0, nil)
		tP, t := typeParam("T", 0, nil)
		uP, u := typeParam("U", 1, nil)
		mapped := types.NewFunctionType(generic(types.Sig([]types.Type{t, types.Number}, u), []string{"v", "k"}))
		sigs = append(sigs,
			generic(types.Sig([]types.Type{source.of(one)}, arrayOf(one)), []string{source.name}, oneP),
			generic(types.SigOptional([]types.Type{source.of(t), mapped, types.Any}, arrayOf(u), []bool{false, false, true}),
				[]string{source.name, "mapfn", "thisArg"}, tP, uP))
	}
	return types.NewOverloadedFunctionType(sigs)
}

// fromAsyncType is the type of Array.fromAsync:
//
//	<T>(iterableOrArrayLike: AsyncIterable<T> | Iterable<T | PromiseLike<T>> | ArrayLike<T | PromiseLike<T>>): Promise<T[]>
//	<T, U>(iterableOrArrayLike: AsyncIterable<T> | Iterable<T> | ArrayLike<T>, mapFn: (value: Awaited<T>, index: number) => U, thisArg?: any): Promise<Awaited<U>[]>
func fromAsyncType(asyncIterable *types.GenericType) *types.ObjectType {
	source := func(t, each types.Type) types.Type {
		return types.NewUnionType(types.NewInstantiatedType(asyncIterable, []types.Type{t, types.Any, types.Any}), iterableOf(each), arrayLikeOf(each))
	}
	oneP, one := typeParam("T", 0, nil)
	tP, t := typeParam("T", 0, nil)
	uP, u := typeParam("U", 1, nil)
	mapped := types.NewFunctionType(generic(types.Sig([]types.Type{awaited(t), types.Number}, u), []string{"value", "index"}))
	return types.NewOverloadedFunctionType([]*types.Signature{
		generic(types.Sig([]types.Type{source(one, orPromiseLike(one))}, promiseOf(arrayOf(one))), []string{"iterableOrArrayLike"}, oneP),
		generic(types.SigOptional([]types.Type{source(t, t), mapped, types.Any}, promiseOf(arrayOf(awaited(u))), []bool{false, false, true}),
			[]string{"iterableOrArrayLike", "mapFn", "thisArg"}, tP, uP),
	})
}
