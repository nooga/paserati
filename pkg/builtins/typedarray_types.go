package builtins

import "github.com/nooga/paserati/pkg/types"

// typedArrayReduceType is the type of reduce on a typed array self of t:
//
//	(callbackfn: (previousValue: T, currentValue: T, currentIndex: number, array: Self) => T): T
//	(callbackfn: (previousValue: T, currentValue: T, currentIndex: number, array: Self) => T, initialValue: T): T
//	<U>(callbackfn: (previousValue: U, currentValue: T, currentIndex: number, array: Self) => U, initialValue: U): U
func typedArrayReduceType(t, self types.Type) *types.ObjectType {
	callback := func(into types.Type) types.Type {
		return types.NewFunctionType(generic(types.Sig([]types.Type{into, t, types.Number, self}, into),
			[]string{"previousValue", "currentValue", "currentIndex", "array"}))
	}
	p, u := typeParam("U", 0, nil)
	names := []string{"callbackfn", "initialValue"}
	return types.NewOverloadedFunctionType([]*types.Signature{
		generic(types.Sig([]types.Type{callback(t)}, t), names[:1]),
		generic(types.Sig([]types.Type{callback(t), t}, t), names),
		generic(types.Sig([]types.Type{callback(u), u}, u), names, p),
	})
}

// typedArraySortType is (compareFn?: (a: T, b: T) => number): Self. In
// BigInt arrays the comparison may return a bigint.
func typedArraySortType(t, self types.Type) types.Type {
	var order types.Type = types.Number
	if t == types.BigInt {
		order = types.NewUnionType(types.Number, types.BigInt)
	}
	compare := types.NewFunctionType(generic(types.Sig([]types.Type{t, t}, order), []string{"a", "b"}))
	return types.NewFunctionType(generic(
		types.SigOptional([]types.Type{compare}, self, []bool{true}), []string{"compareFn"}))
}

// typedArrayFromType is the type of from on the constructor of the typed
// array self of t:
//
//	(arrayLike: ArrayLike<T>): Self
//	<U>(arrayLike: ArrayLike<U>, mapfn: (v: U, k: number) => T, thisArg?: any): Self
//	(elements: Iterable<T>): Self
//	<U>(elements: Iterable<U>, mapfn?: (v: U, k: number) => T, thisArg?: any): Self
func typedArrayFromType(t, self types.Type) *types.ObjectType {
	var sigs []*types.Signature
	for _, source := range []struct {
		name      string
		of        func(types.Type) types.Type
		mapfnLeft bool
	}{{"arrayLike", arrayLikeOf, false}, {"elements", iterableOf, true}} {
		p, u := typeParam("U", 0, nil)
		mapfn := types.NewFunctionType(generic(types.Sig([]types.Type{u, types.Number}, t), []string{"v", "k"}))
		sigs = append(sigs,
			generic(types.Sig([]types.Type{source.of(t)}, self), []string{source.name}),
			generic(types.SigOptional([]types.Type{source.of(u), mapfn, types.Any}, self, []bool{false, source.mapfnLeft, true}),
				[]string{source.name, "mapfn", "thisArg"}, p))
	}
	return types.NewOverloadedFunctionType(sigs)
}

// typedArrayOfType is (...items: T[]): Self.
func typedArrayOfType(t, self types.Type) *types.ObjectType {
	return types.NewFunctionType(generic(types.SigVariadic(nil, self, arrayOf(t)), []string{"items"}))
}

// typedArrayConstructor is the constructor of the typed array self of t:
//
//	new (): Self
//	new (length: number): Self
//	new (array: ArrayLike<T>): Self
//	new (buffer: ArrayBufferLike, byteOffset?: number, length?: number): Self
//	new (elements: Iterable<T>): Self
func typedArrayConstructor(ctx *TypeContext, t types.Type, self *types.ObjectType) *types.ObjectType {
	return types.NewObjectType().
		WithConstructSignature(types.Sig(nil, self)).
		WithConstructSignature(generic(types.Sig([]types.Type{types.Number}, self), []string{"length"})).
		WithConstructSignature(generic(types.Sig([]types.Type{arrayLikeOf(t)}, self), []string{"array"})).
		WithConstructSignature(bufferViewSignature(ctx, self)).
		WithConstructSignature(generic(types.Sig([]types.Type{iterableOf(t)}, self), []string{"elements"})).
		WithProperty("BYTES_PER_ELEMENT", types.Number).
		WithProperty("from", typedArrayFromType(t, self)).
		WithProperty("of", typedArrayOfType(t, self)).
		WithProperty("prototype", self)
}

// bufferViewSignature is new (buffer: ArrayBufferLike, byteOffset?: number,
// length?: number): view.
func bufferViewSignature(ctx *TypeContext, view types.Type) *types.Signature {
	return generic(types.SigOptional([]types.Type{types.NewUnionType(ctx.instance("ArrayBuffer"), ctx.instance("SharedArrayBuffer")), types.Number, types.Number},
		view, []bool{false, true, true}), []string{"buffer", "byteOffset", "length"})
}
