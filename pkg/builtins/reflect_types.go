package builtins

import "github.com/nooga/paserati/pkg/types"

// reflectObjectType is the type of Reflect (the lib's namespace of that name),
// given the Function interface.
func reflectObjectType(function types.Type) *types.ObjectType {
	reflect := types.NewObjectType()
	method := func(name string, sigs ...*types.Signature) {
		reflect.WithProperty(name, types.NewOverloadedFunctionType(sigs))
	}
	propertyKey := types.NewUnionType(types.String, types.Number, types.Symbol)
	object := types.Type(types.NonPrimitive)
	onTarget := func(result types.Type, names []string, params ...types.Type) *types.Signature {
		return generic(types.Sig(append([]types.Type{object}, params...), result), append([]string{"target"}, names...))
	}
	// member is <T extends object, P extends PropertyKey>(target: T,
	// propertyKey: P, ...) with P extends keyof T ? T[P] : any.
	member := func(sig func(t, p, value types.Type) *types.Signature, names ...string) *types.Signature {
		tP, t := constrainedParam("T", 0, object)
		pP, p := constrainedParam("P", 1, propertyKey)
		value := &types.ConditionalType{
			CheckType:   p,
			ExtendsType: &types.KeyofType{OperandType: t},
			TrueType:    &types.IndexedAccessType{ObjectType: t, IndexType: p},
			FalseType:   types.Any,
		}
		return generic(sig(t, p, value), append([]string{"target", "propertyKey"}, names...), tP, pP)
	}

	method("get", member(func(t, p, value types.Type) *types.Signature {
		return types.SigOptional([]types.Type{t, p, types.Unknown}, value, []bool{false, false, true})
	}, "receiver"))
	receiverLast := []bool{false, false, false, true}
	method("set", member(func(t, p, value types.Type) *types.Signature {
		return types.SigOptional([]types.Type{t, p, value, types.Any}, types.Boolean, receiverLast)
	}, "value", "receiver"),
		generic(types.SigOptional([]types.Type{object, propertyKey, types.Any, types.Any}, types.Boolean, receiverLast),
			[]string{"target", "propertyKey", "value", "receiver"}))
	method("has", onTarget(types.Boolean, []string{"propertyKey"}, propertyKey))
	method("deleteProperty", onTarget(types.Boolean, []string{"propertyKey"}, propertyKey))
	method("getPrototypeOf", onTarget(types.NewUnionType(object, types.Null), nil))
	method("setPrototypeOf", onTarget(types.Boolean, []string{"proto"}, types.NewUnionType(object, types.Null)))
	method("defineProperty", onTarget(types.Boolean, []string{"propertyKey", "attributes"}, propertyKey,
		types.NewIntersectionType(propertyDescriptor, types.NewInstantiatedType(types.ThisTypeGeneric, []types.Type{types.Any}))))
	method("getOwnPropertyDescriptor", member(func(t, p, value types.Type) *types.Signature {
		return types.Sig([]types.Type{t, p},
			types.NewUnionType(types.NewInstantiatedType(typedPropertyDescriptor, []types.Type{value}), types.Undefined))
	}))
	method("ownKeys", onTarget(arrayOf(types.NewUnionType(types.String, types.Symbol)), nil))
	method("isExtensible", onTarget(types.Boolean, nil))
	method("preventExtensions", onTarget(types.Boolean, nil))

	// apply<T, A extends readonly any[], R>(target: (this: T, ...argArray: A) => R,
	//   thisArgument: T, argumentsList: Readonly<A>): R
	// apply(target: Function, thisArgument: any, argumentsList: ArrayLike<any>): any
	list := &types.ReadonlyType{InnerType: arrayOf(types.Any)}
	tP, t := typeParam("T", 0, nil)
	aP, a := constrainedParam("A", 1, list)
	rP, r := typeParam("R", 2, nil)
	called := generic(types.SigVariadic(nil, r, a), []string{"argArray"})
	called.ThisType = t
	method("apply",
		generic(types.Sig([]types.Type{types.NewFunctionType(called), t, types.InstantiateAlias(readonlyGeneric, a)}, r),
			[]string{"target", "thisArgument", "argumentsList"}, tP, aP, rP),
		generic(types.Sig([]types.Type{function, types.Any, arrayLikeOf(types.Any)}, types.Any),
			[]string{"target", "thisArgument", "argumentsList"}))

	// construct<A extends readonly any[], R>(target: new (...argArray: A) => R,
	//   argumentsList: Readonly<A>, newTarget?: Function): R
	// construct(target: Function, argumentsList: ArrayLike<any>, newTarget?: Function): any
	argsP, args := constrainedParam("A", 0, list)
	madeP, made := typeParam("R", 1, nil)
	constructor := types.NewObjectType().WithConstructSignature(generic(types.SigVariadic(nil, made, args), []string{"argArray"}))
	newTargetLast := []bool{false, false, true}
	names := []string{"target", "argumentsList", "newTarget"}
	method("construct",
		generic(types.SigOptional([]types.Type{constructor, types.InstantiateAlias(readonlyGeneric, args), function}, made, newTargetLast), names, argsP, madeP),
		generic(types.SigOptional([]types.Type{function, arrayLikeOf(types.Any), function}, types.Any, newTargetLast), names))
	return reflect
}
