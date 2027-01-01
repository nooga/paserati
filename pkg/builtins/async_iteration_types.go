package builtins

import "github.com/nooga/paserati/pkg/types"

// asyncIteratorKey names the member [Symbol.asyncIterator].
const asyncIteratorKey = "@@symbol:asyncIterator"

var asyncIteratorGeneric, asyncIterableGeneric = makeAsyncIteration()

// makeAsyncIteration makes
//
//	interface AsyncIterator<T, TReturn = any, TNext = any> {
//	  next(value?: TNext): Promise<IteratorResult<T, TReturn>>;
//	  return?(value?: TReturn | PromiseLike<TReturn>): Promise<IteratorResult<T, TReturn>>;
//	  throw?(e?: any): Promise<IteratorResult<T, TReturn>>;
//	}
//	interface AsyncIterable<T, TReturn = any, TNext = any> {
//	  [Symbol.asyncIterator](): AsyncIterator<T, TReturn, TNext>;
//	}
func makeAsyncIteration() (iterator, iterable *types.GenericType) {
	params := func() ([]*types.TypeParameter, []types.Type) {
		tP, t := typeParam("T", 0, nil)
		rP, r := typeParam("TReturn", 1, types.Any)
		nP, n := typeParam("TNext", 2, types.Any)
		return []*types.TypeParameter{tP, rP, nP}, []types.Type{t, r, n}
	}

	ps, args := params()
	t, ret, next := args[0], args[1], args[2]
	result := promiseOf(types.IteratorResultOf(t, ret))
	body := types.NewObjectType()
	body.WithProperty("next", types.NewOptionalFunction([]types.Type{next}, result, []bool{true}))
	optionalMember(body, "return", types.NewOptionalFunction([]types.Type{orPromiseLike(ret)}, result, []bool{true}))
	optionalMember(body, "throw", types.NewOptionalFunction([]types.Type{types.Any}, result, []bool{true}))
	body.IsInterface = true
	body.GenericName, body.GenericArgs = "AsyncIterator", args
	iterator = &types.GenericType{Name: "AsyncIterator", TypeParameters: ps, Body: body}

	ps, args = params()
	body = types.NewObjectType().WithProperty(asyncIteratorKey,
		types.NewSimpleFunction(nil, types.NewInstantiatedType(iterator, args)))
	body.IsInterface = true
	body.GenericName, body.GenericArgs = "AsyncIterable", args
	iterable = types.NewGenericType("AsyncIterable", ps, body)
	return iterator, iterable
}
