package builtins

import "github.com/nooga/paserati/pkg/types"

var (
	arrayLikeGeneric        = makeArrayLike("ArrayLike")
	typedPropertyDescriptor = makeTypedPropertyDescriptor()
	propertyDescriptor      = makePropertyDescriptor()
	propertyDescriptorMap   = makePropertyDescriptorMap()
	readonlyGeneric         = makeReadonly()
)

// makeArrayLike is the interface name<T> { readonly length: number;
// readonly [n: number]: T }.
func makeArrayLike(name string) *types.GenericType {
	p, t := typeParam("T", 0, nil)
	body := types.NewObjectType().WithProperty("length", types.Number)
	body.ReadOnlyProperties = map[string]bool{"length": true}
	body.IndexSignatures = []*types.IndexSignature{{KeyType: types.Number, ValueType: t, Readonly: true}}
	body.IsInterface = true
	body.GenericName, body.GenericArgs = name, []types.Type{t}
	return types.NewGenericType(name, []*types.TypeParameter{p}, body)
}

// makeTypedPropertyDescriptor is
//
//	interface TypedPropertyDescriptor<T> { enumerable?: boolean; configurable?: boolean;
//	  writable?: boolean; value?: T; get?: () => T; set?: (value: T) => void }
func makeTypedPropertyDescriptor() *types.GenericType {
	p, t := typeParam("T", 0, nil)
	body := descriptorOf(t)
	body.GenericName, body.GenericArgs = "TypedPropertyDescriptor", []types.Type{t}
	return types.NewGenericType("TypedPropertyDescriptor", []*types.TypeParameter{p}, body)
}

func makePropertyDescriptor() *types.ObjectType {
	body := descriptorOf(types.Any)
	body.DisplayName = "PropertyDescriptor"
	return body
}

func descriptorOf(value types.Type) *types.ObjectType {
	body := types.NewObjectType()
	optionalMember(body, "enumerable", types.Boolean)
	optionalMember(body, "configurable", types.Boolean)
	optionalMember(body, "writable", types.Boolean)
	optionalMember(body, "value", value)
	optionalMember(body, "get", types.NewSimpleFunction(nil, value))
	optionalMember(body, "set", types.NewFunctionType(&types.Signature{
		ParameterNames: []string{"value"}, ParameterTypes: []types.Type{value}, ReturnType: types.Void}))
	body.IsInterface = true
	return body
}

// makePropertyDescriptorMap is the interface { [key: PropertyKey]: PropertyDescriptor }.
func makePropertyDescriptorMap() *types.ObjectType {
	body := types.NewObjectType()
	for _, key := range []types.Type{types.String, types.Number, types.Symbol} {
		body.IndexSignatures = append(body.IndexSignatures, &types.IndexSignature{KeyType: key, ValueType: propertyDescriptor})
	}
	body.IsInterface = true
	body.DisplayName = "PropertyDescriptorMap"
	return body
}

// makeReadonly is type Readonly<T> = { readonly [P in keyof T]: T[P] }.
func makeReadonly() *types.GenericType {
	p, t := typeParam("T", 0, nil)
	_, key := typeParam("P", 1, nil)
	return types.NewGenericType("Readonly", []*types.TypeParameter{p}, &types.MappedType{
		TypeParameter:    "P",
		ConstraintType:   &types.KeyofType{OperandType: t},
		ValueType:        &types.IndexedAccessType{ObjectType: t, IndexType: key},
		ReadonlyModifier: "+",
	})
}

func arrayLikeOf(t types.Type) types.Type {
	return types.NewInstantiatedType(arrayLikeGeneric, []types.Type{t})
}

func iterableOf(t types.Type) types.Type {
	return types.NewInstantiatedType(types.IterableGeneric, []types.Type{t, types.Any, types.Any})
}

func arrayOf(t types.Type) *types.ArrayType { return &types.ArrayType{ElementType: t} }

// addObjectStatics gives ctor the static methods of the lib's ObjectConstructor.
func addObjectStatics(ctor *types.ObjectType, propertyKey types.Type) {
	none := types.NewObjectType() // {}
	orNull := types.NewUnionType(types.NonPrimitive, types.Null)
	same := func(t types.Type) types.Type { return t }
	marked := func(t types.Type) types.Type {
		return types.NewIntersectionType(t, types.NewInstantiatedType(types.ThisTypeGeneric, []types.Type{types.Any}))
	}
	method := func(name string, sigs ...*types.Signature) {
		ctor.WithProperty(name, types.NewOverloadedFunctionType(sigs))
	}
	plain := func(result types.Type, names []string, params ...types.Type) *types.Signature {
		return generic(types.Sig(params, result), names)
	}
	o := []string{"o"}

	// create(o: object | null): any
	// create(o: object | null, properties: PropertyDescriptorMap & ThisType<any>): any
	method("create", plain(types.Any, o, orNull),
		plain(types.Any, []string{"o", "properties"}, orNull, marked(propertyDescriptorMap)))
	// keys(o: object): string[]; keys(o: {}): string[]
	method("keys", plain(arrayOf(types.String), o, types.NonPrimitive), plain(arrayOf(types.String), o, none))
	method("getOwnPropertyNames", plain(arrayOf(types.String), o, types.Any))
	method("getOwnPropertySymbols", plain(arrayOf(types.Symbol), o, types.Any))
	method("hasOwn", plain(types.Boolean, []string{"o", "v"}, types.NonPrimitive, propertyKey))
	method("is", plain(types.Boolean, []string{"value1", "value2"}, types.Any, types.Any))
	for _, name := range []string{"isExtensible", "isFrozen", "isSealed"} {
		method(name, plain(types.Boolean, o, types.Any))
	}
	method("getPrototypeOf", plain(types.Any, o, types.Any))
	method("setPrototypeOf", plain(types.Any, []string{"o", "proto"}, types.Any, orNull))

	// values<T>(o: { [s: string]: T } | ArrayLike<T>): T[]
	// values(o: {}): any[]
	members := func(result func(t types.Type) types.Type) []*types.Signature {
		p, t := typeParam("T", 0, nil)
		named := types.NewObjectType()
		named.IndexSignatures = []*types.IndexSignature{{ParamName: "s", KeyType: types.String, ValueType: t}}
		return []*types.Signature{
			generic(types.Sig([]types.Type{types.NewUnionType(named, arrayLikeOf(t))}, arrayOf(result(t))), o, p),
			plain(arrayOf(result(types.Any)), o, none),
		}
	}
	method("values", members(same)...)
	method("entries", members(func(t types.Type) types.Type {
		return &types.TupleType{ElementTypes: []types.Type{types.String, t}}
	})...)

	// fromEntries<T = any>(entries: Iterable<readonly [PropertyKey, T]>): { [k: string]: T }
	// fromEntries(entries: Iterable<readonly any[]>): any
	entryP, entryT := typeParam("T", 0, types.Any)
	entry := &types.ReadonlyType{InnerType: &types.TupleType{ElementTypes: []types.Type{propertyKey, entryT}}}
	made := types.NewObjectType()
	made.IndexSignatures = []*types.IndexSignature{{ParamName: "k", KeyType: types.String, ValueType: entryT}}
	method("fromEntries", generic(types.Sig([]types.Type{iterableOf(entry)}, made), []string{"entries"}, entryP),
		plain(types.Any, []string{"entries"}, iterableOf(&types.ReadonlyType{InnerType: arrayOf(types.Any)})))

	method("assign", assignSignature(2), assignSignature(3), assignSignature(4),
		generic(types.SigVariadic([]types.Type{types.NonPrimitive}, types.Any, arrayOf(types.Any)), []string{"target", "sources"}))

	// name<T>(o: T, ...): result(T)
	ofGiven := func(name string, result func(t types.Type) types.Type, names []string, params ...types.Type) {
		p, t := typeParam("T", 0, nil)
		method(name, generic(types.Sig(append([]types.Type{t}, params...), result(t)), append([]string{"o"}, names...), p))
	}
	ofGiven("seal", same, nil)
	ofGiven("preventExtensions", same, nil)
	ofGiven("defineProperty", same, []string{"p", "attributes"}, propertyKey, marked(propertyDescriptor))
	ofGiven("defineProperties", same, []string{"properties"}, marked(propertyDescriptorMap))
	method("getOwnPropertyDescriptor",
		plain(types.NewUnionType(propertyDescriptor, types.Undefined), []string{"o", "p"}, types.Any, propertyKey))
	// getOwnPropertyDescriptors<T>(o: T): { [P in keyof T]: TypedPropertyDescriptor<T[P]> } & { [x: string]: PropertyDescriptor }
	ofGiven("getOwnPropertyDescriptors", func(t types.Type) types.Type {
		_, key := typeParam("P", 0, nil)
		others := types.NewObjectType()
		others.IndexSignatures = []*types.IndexSignature{{ParamName: "x", KeyType: types.String, ValueType: propertyDescriptor}}
		return types.NewIntersectionType(&types.MappedType{
			TypeParameter:  "P",
			ConstraintType: &types.KeyofType{OperandType: t},
			ValueType: types.NewInstantiatedType(typedPropertyDescriptor,
				[]types.Type{&types.IndexedAccessType{ObjectType: t, IndexType: key}}),
		}, others)
	}, nil)
}

// assignSignature is assign<T extends {}, U, ...>(target: T, source: U, ...): T & U & ...
// of n parameters.
func assignSignature(n int) *types.Signature {
	params := make([]*types.TypeParameter, n)
	args := make([]types.Type, n)
	for i := range params {
		params[i], args[i] = typeParam([]string{"T", "U", "V", "W"}[i], i, nil)
	}
	params[0].Constraint = types.NewObjectType()
	names := []string{"target", "source1", "source2", "source3"}[:n]
	if n == 2 {
		names = []string{"target", "source"}
	}
	return generic(types.Sig(args, types.NewIntersectionType(args...)), names, params...)
}

// freezeType is the type of Object.freeze, given the Function interface:
//
//	freeze<T extends Function>(f: T): T
//	freeze<T extends { [idx: string]: U | null | undefined | object }, U extends string | bigint | number | boolean | symbol>(o: T): Readonly<T>
//	freeze<T>(o: T): Readonly<T>
func freezeType(function types.Type) *types.ObjectType {
	frozen := func(t types.Type) types.Type { return types.InstantiateAlias(readonlyGeneric, t) }
	fP, f := constrainedParam("T", 0, function)
	uP, u := constrainedParam("U", 1, types.NewUnionType(types.String, types.BigInt, types.Number, types.Boolean, types.Symbol))
	members := types.NewObjectType()
	members.IndexSignatures = []*types.IndexSignature{{ParamName: "idx", KeyType: types.String,
		ValueType: types.NewUnionType(u, types.Null, types.Undefined, types.NonPrimitive)}}
	oP, o := constrainedParam("T", 0, members)
	aP, a := typeParam("T", 0, nil)
	return types.NewOverloadedFunctionType([]*types.Signature{
		generic(types.Sig([]types.Type{f}, f), []string{"f"}, fP),
		generic(types.Sig([]types.Type{o}, frozen(o)), []string{"o"}, oP, uP),
		generic(types.Sig([]types.Type{a}, frozen(a)), []string{"o"}, aP),
	})
}

// wrapperSignature is new (value?: any): wrapper, as Object, Number, String
// and Boolean have.
func wrapperSignature(wrapper types.Type) *types.Signature {
	return generic(types.SigOptional([]types.Type{types.Any}, wrapper, []bool{true}), []string{"value"})
}
