package types

import "github.com/nooga/paserati/pkg/vm"

// The lib's iteration-protocol result types, shared by the generator types
// (lib.es2015.iterable):
//
//	interface IteratorYieldResult<TYield> { done?: false; value: TYield }
//	interface IteratorReturnResult<TReturn> { done: true; value: TReturn }
//	type IteratorResult<T, TReturn = any> = IteratorYieldResult<T> | IteratorReturnResult<TReturn>
var IteratorYieldResultGeneric, IteratorReturnResultGeneric, IteratorResultGeneric = makeIteratorResultGenerics()

func makeIteratorResultGenerics() (*GenericType, *GenericType, *GenericType) {
	yP := NewTypeParameter("TYield", 0, nil)
	yT := &TypeParameterType{Parameter: yP}
	yieldBody := NewObjectType()
	yieldBody.WithProperty("done", &LiteralType{Value: vm.BooleanValue(false)})
	yieldBody.OptionalProperties["done"] = true
	yieldBody.WithProperty("value", yT)
	yieldBody.IsInterface = true
	yieldBody.GenericName, yieldBody.GenericArgs = "IteratorYieldResult", []Type{yT}
	yieldGeneric := NewGenericType("IteratorYieldResult", []*TypeParameter{yP}, yieldBody)

	rP := NewTypeParameter("TReturn", 0, nil)
	rT := &TypeParameterType{Parameter: rP}
	returnBody := NewObjectType().
		WithProperty("done", &LiteralType{Value: vm.BooleanValue(true)}).
		WithProperty("value", rT)
	returnBody.IsInterface = true
	returnBody.GenericName, returnBody.GenericArgs = "IteratorReturnResult", []Type{rT}
	returnGeneric := NewGenericType("IteratorReturnResult", []*TypeParameter{rP}, returnBody)

	t := NewTypeParameter("T", 0, nil)
	ret := NewTypeParameter("TReturn", 1, nil)
	ret.Default = Any
	result := NewGenericType("IteratorResult", []*TypeParameter{t, ret}, NewUnionType(
		NewInstantiatedType(yieldGeneric, []Type{&TypeParameterType{Parameter: t}}),
		NewInstantiatedType(returnGeneric, []Type{&TypeParameterType{Parameter: ret}})))
	return yieldGeneric, returnGeneric, result
}

// IteratorResultOf is IteratorResult<t, ret>.
func IteratorResultOf(t, ret Type) Type {
	return InstantiateAlias(IteratorResultGeneric, t, ret)
}

// Iterator<T, TReturn = any, TNext = any>, Iterable<T, TReturn = any,
// TNext = any> and IterableIterator<T, TReturn = any, TNext = any>, the
// protocol interfaces the builtin collections are typed against.
var IteratorGeneric, IterableGeneric, IterableIteratorGeneric = makeIterationGenerics()

func makeIterationGenerics() (*GenericType, *GenericType, *GenericType) {
	params := func() (*TypeParameter, *TypeParameter, *TypeParameter, Type, Type, Type) {
		t := NewTypeParameter("T", 0, nil)
		ret := NewTypeParameter("TReturn", 1, nil)
		ret.Default = Any
		next := NewTypeParameter("TNext", 2, nil)
		next.Default = Any
		return t, ret, next, &TypeParameterType{Parameter: t}, &TypeParameterType{Parameter: ret}, &TypeParameterType{Parameter: next}
	}
	protocol := func(o *ObjectType, t, ret, next Type) {
		o.WithProperty("next", NewOptionalFunction([]Type{next}, IteratorResultOf(t, ret), []bool{true}))
		o.WithProperty("return", NewOptionalFunction([]Type{ret}, IteratorResultOf(t, ret), []bool{true}))
		o.WithProperty("throw", NewOptionalFunction([]Type{Any}, IteratorResultOf(t, ret), []bool{true}))
		o.OptionalProperties["return"], o.OptionalProperties["throw"] = true, true
	}

	// interface Iterator<T, TReturn, TNext> { next(value?: TNext): IteratorResult<T, TReturn>;
	//   return?(value?: TReturn): ...; throw?(e?: any): ... }
	p0, p1, p2, t0, t1, t2 := params()
	iteratorGeneric := &GenericType{Name: "Iterator", TypeParameters: []*TypeParameter{p0, p1, p2}}
	iteratorBody := NewObjectType()
	protocol(iteratorBody, t0, t1, t2)
	iteratorBody.IsInterface = true
	iteratorBody.GenericName, iteratorBody.GenericArgs = "Iterator", []Type{t0, t1, t2}
	iteratorGeneric.Body = iteratorBody

	// interface Iterable<T, TReturn, TNext> { [Symbol.iterator](): Iterator<T, TReturn, TNext> }
	q0, q1, q2, u0, u1, u2 := params()
	iterableBody := NewObjectType().WithProperty("__COMPUTED_PROPERTY__",
		NewSimpleFunction(nil, NewInstantiatedType(iteratorGeneric, []Type{u0, u1, u2})))
	iterableBody.IsInterface = true
	iterableBody.GenericName, iterableBody.GenericArgs = "Iterable", []Type{u0, u1, u2}
	iterableGeneric := NewGenericType("Iterable", []*TypeParameter{q0, q1, q2}, iterableBody)

	// interface IterableIterator<T, TReturn, TNext> extends Iterator<T, TReturn, TNext>
	// { [Symbol.iterator](): IterableIterator<T, TReturn, TNext> }
	r0, r1, r2, v0, v1, v2 := params()
	iterIterGeneric := &GenericType{Name: "IterableIterator", TypeParameters: []*TypeParameter{r0, r1, r2}}
	iterIterBody := NewObjectType()
	protocol(iterIterBody, v0, v1, v2)
	iterIterBody.WithProperty("__COMPUTED_PROPERTY__", NewSimpleFunction(nil,
		NewInstantiatedType(iterIterGeneric, []Type{v0, v1, v2})))
	iterIterBody.IsInterface = true
	iterIterBody.GenericName, iterIterBody.GenericArgs = "IterableIterator", []Type{v0, v1, v2}
	iterIterGeneric.Body = iterIterBody

	return iteratorGeneric, iterableGeneric, iterIterGeneric
}

// IteratorObjectGeneric is lib.es2015.iterable's IteratorObject<T, TReturn =
// unknown, TNext = unknown> with the helper methods lib.es2025.iterator adds.
var IteratorObjectGeneric = makeIteratorObject()

// CollectionIterators are the iterators the built-in collections return. Each
// extends IteratorObject<T, BuiltinIteratorReturn, unknown>.
type CollectionIterators struct {
	Array, Map, Set, String, RegExp    *GenericType
	URLSearchParams, Headers, FormData *GenericType
}

// The collections' iterators under strictBuiltinIteratorReturn, where
// BuiltinIteratorReturn is undefined, and without it, where it is any.
var (
	StrictIterators = makeCollectionIterators(Undefined)
	LooseIterators  = makeCollectionIterators(Any)
)

func makeCollectionIterators(ret Type) *CollectionIterators {
	return &CollectionIterators{
		Array:  makeBuiltinIterator("ArrayIterator", ret),
		Map:    makeBuiltinIterator("MapIterator", ret),
		Set:    makeBuiltinIterator("SetIterator", ret),
		String: makeBuiltinIterator("StringIterator", ret),
		RegExp: makeBuiltinIterator("RegExpStringIterator", ret),

		URLSearchParams: makeBuiltinIterator("URLSearchParamsIterator", ret),
		Headers:         makeBuiltinIterator("HeadersIterator", ret),
		FormData:        makeBuiltinIterator("FormDataIterator", ret),
	}
}

func makeIteratorObject() *GenericType {
	t, ret, next := NewTypeParameter("T", 0, nil), NewTypeParameter("TReturn", 1, nil), NewTypeParameter("TNext", 2, nil)
	ret.Default, next.Default = Unknown, Unknown
	args := []Type{&TypeParameterType{Parameter: t}, &TypeParameterType{Parameter: ret}, &TypeParameterType{Parameter: next}}
	g := &GenericType{Name: "IteratorObject", TypeParameters: []*TypeParameter{t, ret, next}}
	body := NewObjectType()
	addIteratorProtocol(body, args[0], args[1], args[2], NewInstantiatedType(g, args))
	addIteratorHelpers(body, args[0], g)
	body.IsInterface = true
	body.GenericName, body.GenericArgs = g.Name, args
	g.Body = body
	return g
}

func makeBuiltinIterator(name string, ret Type) *GenericType {
	t := NewTypeParameter("T", 0, nil)
	tT := &TypeParameterType{Parameter: t}
	g := &GenericType{Name: name, TypeParameters: []*TypeParameter{t}}
	body := NewObjectType()
	addIteratorProtocol(body, tT, ret, Unknown, NewInstantiatedType(g, []Type{tT}))
	addIteratorHelpers(body, tT, IteratorObjectGeneric)
	body.IsInterface = true
	body.GenericName, body.GenericArgs = name, []Type{tT}
	g.Body = body
	return g
}

// addIteratorProtocol gives o next, return and throw, and the
// [Symbol.iterator] that returns self.
func addIteratorProtocol(o *ObjectType, t, ret, next, self Type) {
	o.WithProperty("next", NewOptionalFunction([]Type{next}, IteratorResultOf(t, ret), []bool{true}))
	o.WithProperty("return", NewOptionalFunction([]Type{ret}, IteratorResultOf(t, ret), []bool{true}))
	o.WithProperty("throw", NewOptionalFunction([]Type{Any}, IteratorResultOf(t, ret), []bool{true}))
	o.OptionalProperties["return"], o.OptionalProperties["throw"] = true, true
	o.WithProperty("__COMPUTED_PROPERTY__", NewSimpleFunction(nil, self))
}

// addIteratorHelpers gives o the iterator helper methods over elements of
// type t. object is the generic IteratorObject.
func addIteratorHelpers(o *ObjectType, t Type, object *GenericType) {
	objectOf := func(t Type) Type { return NewInstantiatedType(object, []Type{t, Undefined, Unknown}) }
	param := func(name string, constraint Type) (*TypeParameter, Type) {
		p := &TypeParameter{Name: name, Constraint: constraint}
		return p, &TypeParameterType{Parameter: p}
	}
	callback := func(ret Type) Type {
		return NewFunctionType(&Signature{ParameterNames: []string{"value", "index"}, ParameterTypes: []Type{t, Number}, ReturnType: ret})
	}
	method := func(name string, sigs ...*Signature) {
		o.WithProperty(name, &ObjectType{CallSignatures: sigs})
	}
	taking := func(params []string, paramTypes []Type, ret Type, of ...*TypeParameter) *Signature {
		return &Signature{TypeParameters: of, ParameterNames: params, ParameterTypes: paramTypes, ReturnType: ret}
	}

	u, uT := param("U", nil)
	method("map", taking([]string{"callbackfn"}, []Type{callback(uT)}, objectOf(uT), u))
	s, sT := param("S", t)
	is := &TypePredicateType{ParameterName: "value", Type: sT}
	method("filter",
		taking([]string{"predicate"}, []Type{callback(is)}, objectOf(sT), s),
		taking([]string{"predicate"}, []Type{callback(Unknown)}, objectOf(t)))
	method("take", taking([]string{"limit"}, []Type{Number}, objectOf(t)))
	method("drop", taking([]string{"count"}, []Type{Number}, objectOf(t)))
	m, mT := param("U", nil)
	method("flatMap", taking([]string{"callback"}, []Type{callback(NewUnionType(
		NewInstantiatedType(IteratorGeneric, []Type{mT, Unknown, Undefined}),
		NewInstantiatedType(IterableGeneric, []Type{mT, Unknown, Undefined})))}, objectOf(mT), m))
	reducer := func(acc Type) Type {
		return NewFunctionType(&Signature{ParameterNames: []string{"previousValue", "currentValue", "currentIndex"},
			ParameterTypes: []Type{acc, t, Number}, ReturnType: acc})
	}
	r, rT := param("U", nil)
	method("reduce",
		taking([]string{"callbackfn"}, []Type{reducer(t)}, t),
		taking([]string{"callbackfn", "initialValue"}, []Type{reducer(t), t}, t),
		taking([]string{"callbackfn", "initialValue"}, []Type{reducer(rT), rT}, rT, r))
	method("toArray", taking(nil, nil, &ArrayType{ElementType: t}))
	method("forEach", taking([]string{"callbackfn"}, []Type{callback(Void)}, Void))
	method("some", taking([]string{"predicate"}, []Type{callback(Unknown)}, Boolean))
	method("every", taking([]string{"predicate"}, []Type{callback(Unknown)}, Boolean))
	f, fT := param("S", t)
	method("find",
		taking([]string{"predicate"}, []Type{callback(&TypePredicateType{ParameterName: "value", Type: fT})}, NewUnionType(fT, Undefined), f),
		taking([]string{"predicate"}, []Type{callback(Unknown)}, NewUnionType(t, Undefined)))
}
