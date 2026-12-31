package builtins

import (
	"github.com/nooga/paserati/pkg/types"
	"github.com/nooga/paserati/pkg/vm"
)

// The lib's results of Promise.allSettled and Promise.withResolvers:
//
//	interface PromiseFulfilledResult<T> { status: "fulfilled"; value: T }
//	interface PromiseRejectedResult { status: "rejected"; reason: any }
//	type PromiseSettledResult<T> = PromiseFulfilledResult<T> | PromiseRejectedResult
//	interface PromiseWithResolvers<T> { promise: Promise<T>;
//	  resolve: (value: T | PromiseLike<T>) => void; reject: (reason?: any) => void }
var (
	promiseFulfilledResult = makePromiseFulfilledResult()
	promiseRejectedResult  = makePromiseRejectedResult()
	promiseSettledResult   = makePromiseSettledResult()
)

func makePromiseFulfilledResult() *types.GenericType {
	p, t := typeParam("T", 0, nil)
	body := types.NewObjectType().
		WithProperty("status", &types.LiteralType{Value: vm.NewString("fulfilled")}).
		WithProperty("value", t)
	body.IsInterface = true
	body.GenericName, body.GenericArgs = "PromiseFulfilledResult", []types.Type{t}
	return types.NewGenericType("PromiseFulfilledResult", []*types.TypeParameter{p}, body)
}

func makePromiseRejectedResult() *types.ObjectType {
	body := types.NewObjectType().
		WithProperty("status", &types.LiteralType{Value: vm.NewString("rejected")}).
		WithProperty("reason", types.Any)
	body.IsInterface = true
	body.DisplayName = "PromiseRejectedResult"
	return body
}

func makePromiseSettledResult() *types.GenericType {
	p, t := typeParam("T", 0, nil)
	return types.NewGenericType("PromiseSettledResult", []*types.TypeParameter{p},
		types.NewUnionType(types.NewInstantiatedType(promiseFulfilledResult, []types.Type{t}), promiseRejectedResult))
}

func makePromiseWithResolvers() *types.GenericType {
	p, t := typeParam("T", 0, nil)
	body := types.NewObjectType().
		WithProperty("promise", promiseOf(t)).
		WithProperty("resolve", types.NewSimpleFunction([]types.Type{orPromiseLike(t)}, types.Void)).
		WithProperty("reject", types.NewOptionalFunction([]types.Type{types.Any}, types.Void, []bool{true}))
	body.IsInterface = true
	body.GenericName, body.GenericArgs = "PromiseWithResolvers", []types.Type{t}
	return types.NewGenericType("PromiseWithResolvers", []*types.TypeParameter{p}, body)
}

func promiseOf(t types.Type) types.Type {
	return types.NewInstantiatedType(types.PromiseGeneric, []types.Type{t})
}

// orPromiseLike is t | PromiseLike<t>.
func orPromiseLike(t types.Type) types.Type {
	return types.NewUnionType(t, types.NewInstantiatedType(types.PromiseLikeGeneric, []types.Type{t}))
}

// addPromiseStatics gives ctor the static methods of lib.es2015.promise and
// later (interface PromiseConstructor).
func addPromiseStatics(ctor *types.ObjectType, withResolvers *types.GenericType) {
	settled := func(t types.Type) types.Type {
		return types.NewInstantiatedType(promiseSettledResult, []types.Type{t})
	}
	same := func(t types.Type) types.Type { return t }

	// all<T extends readonly unknown[] | []>(values: T): Promise<{ -readonly [P in keyof T]: Awaited<T[P]> }>
	// all<T>(values: Iterable<T | PromiseLike<T>>): Promise<Awaited<T>[]>
	ctor.WithProperty("all", combinator(mappedValues(same), listOf(same)))
	ctor.WithProperty("allSettled", combinator(mappedValues(settled), listOf(settled)))
	// race<T extends readonly unknown[] | []>(values: T): Promise<Awaited<T[number]>>
	// race<T>(values: Iterable<T | PromiseLike<T>>): Promise<Awaited<T>>
	oneOf := func(t types.Type) types.Type {
		return awaited(&types.IndexedAccessType{ObjectType: t, IndexType: types.Number})
	}
	ctor.WithProperty("race", combinator(oneOf, awaited))
	ctor.WithProperty("any", combinator(oneOf, awaited))

	// reject<T = never>(reason?: any): Promise<T>
	rejectP, rejectT := typeParam("T", 0, types.Never)
	reject := types.SigOptional([]types.Type{types.Any}, promiseOf(rejectT), []bool{true})
	ctor.WithProperty("reject", types.NewFunctionType(generic(reject, []string{"reason"}, rejectP)))

	// resolve(): Promise<void>
	// resolve<T>(value: T): Promise<Awaited<T>>
	// resolve<T>(value: T | PromiseLike<T>): Promise<Awaited<T>>
	oneP, oneT := typeParam("T", 0, nil)
	likeP, likeT := typeParam("T", 0, nil)
	ctor.WithProperty("resolve", types.NewOverloadedFunctionType([]*types.Signature{
		types.Sig(nil, promiseOf(types.Void)),
		generic(types.Sig([]types.Type{oneT}, promiseOf(awaited(oneT))), []string{"value"}, oneP),
		generic(types.Sig([]types.Type{orPromiseLike(likeT)}, promiseOf(awaited(likeT))), []string{"value"}, likeP),
	}))

	// withResolvers<T>(): PromiseWithResolvers<T>
	resolversP, resolversT := typeParam("T", 0, nil)
	ctor.WithProperty("withResolvers", types.NewFunctionType(generic(
		types.Sig(nil, types.NewInstantiatedType(withResolvers, []types.Type{resolversT})), nil, resolversP)))

	// try<T, U extends unknown[]>(callbackFn: (...args: U) => T | PromiseLike<T>, ...args: U): Promise<Awaited<T>>
	tryP, tryT := typeParam("T", 0, nil)
	tryArgsP, tryArgsT := constrainedParam("U", 1, &types.ArrayType{ElementType: types.Unknown})
	callback := types.NewVariadicFunction(nil, orPromiseLike(tryT), tryArgsT)
	ctor.WithProperty("try", types.NewFunctionType(generic(
		types.SigVariadic([]types.Type{callback}, promiseOf(awaited(tryT)), tryArgsT), []string{"callbackFn", "args"}, tryP, tryArgsP)))
}

// combinator is the two overloads of all, race, any and allSettled, which
// resolve to ofTuple of the array or tuple given and to ofIterable of what the
// iterable given holds.
func combinator(ofTuple, ofIterable func(types.Type) types.Type) *types.ObjectType {
	tupleP, tupleT := constrainedParam("T", 0, types.NewUnionType(
		types.NewReadonlyType(&types.ArrayType{ElementType: types.Unknown}), &types.TupleType{}))
	itemP, itemT := typeParam("T", 0, nil)
	iterable := types.NewInstantiatedType(types.IterableGeneric, []types.Type{orPromiseLike(itemT), types.Any, types.Any})
	return types.NewOverloadedFunctionType([]*types.Signature{
		generic(types.Sig([]types.Type{tupleT}, promiseOf(ofTuple(tupleT))), []string{"values"}, tupleP),
		generic(types.Sig([]types.Type{iterable}, promiseOf(ofIterable(itemT))), []string{"values"}, itemP),
	})
}

// mappedValues is { -readonly [P in keyof T]: result<Awaited<T[P]>> }.
func mappedValues(result func(types.Type) types.Type) func(types.Type) types.Type {
	return func(t types.Type) types.Type {
		_, key := typeParam("P", 0, nil)
		return &types.MappedType{
			TypeParameter:    "P",
			ConstraintType:   &types.KeyofType{OperandType: t},
			ValueType:        result(awaited(&types.IndexedAccessType{ObjectType: t, IndexType: key})),
			ReadonlyModifier: "-",
		}
	}
}

func listOf(result func(types.Type) types.Type) func(types.Type) types.Type {
	return func(t types.Type) types.Type { return &types.ArrayType{ElementType: result(awaited(t))} }
}

// awaited is the lib's Awaited<t>, whatever the program names Awaited.
func awaited(t types.Type) types.Type {
	return &types.GenericTypeAliasForwardReference{AliasName: "Awaited", TypeArguments: []types.Type{t}, Scope: noScope}
}

func constrainedParam(name string, index int, constraint types.Type) (*types.TypeParameter, types.Type) {
	p := types.NewTypeParameter(name, index, constraint)
	return p, &types.TypeParameterType{Parameter: p}
}

func noScope(string) (types.Type, bool) { return nil, false }

func generic(sig *types.Signature, names []string, params ...*types.TypeParameter) *types.Signature {
	sig.TypeParameters = params
	sig.ParameterNames = names
	return sig
}
