package builtins

import "github.com/nooga/paserati/pkg/types"

// readonlyArrayLacks are the Array members ReadonlyArray does not have.
var readonlyArrayLacks = map[string]bool{
	"push": true, "pop": true, "shift": true, "unshift": true, "splice": true,
	"sort": true, "reverse": true, "fill": true, "copyWithin": true,
}

// arraySubtype is an interface name that extends Array<elem>, or
// ReadonlyArray<elem>. The Array initializer has run.
func (ctx *TypeContext) arraySubtype(name string, elem types.Type, readonly bool) *types.ObjectType {
	t := types.NewObjectType()
	t.IsInterface = true
	t.DisplayName = name
	var array types.Type = &types.ArrayType{ElementType: elem}
	if readonly {
		array = types.NewReadonlyType(array)
	}
	t.BaseTypes = []types.Type{array}
	t.IndexSignatures = []*types.IndexSignature{{KeyType: types.Number, ValueType: elem, Readonly: readonly}}
	t.WithProperty("length", types.Number)
	if ctx.arrayPrototype != nil {
		for _, member := range ctx.arrayPrototype.PropertyNames() {
			if !readonly || !readonlyArrayLacks[member] {
				t.WithProperty(member, types.ElementMethod(ctx.arrayPrototype.Props()[member], elem))
			}
		}
	}
	return t
}

// defineMatchTypes declares what a match of a regular expression is:
//
//	interface RegExpMatchArray extends Array<string> { index?: number; input?: string; 0: string;
//	  groups?: { [key: string]: string }; indices?: RegExpIndicesArray }
//	interface RegExpExecArray extends Array<string> { index: number; input: string; ... }
//	interface RegExpIndicesArray extends Array<[number, number]> { groups?: { [key: string]: [number, number] } }
func defineMatchTypes(ctx *TypeContext) (match, exec types.Type, err error) {
	byName := func(value types.Type) types.Type {
		t := types.NewObjectType()
		t.IndexSignatures = []*types.IndexSignature{{KeyType: types.String, ValueType: value}}
		return t
	}
	span := &types.TupleType{ElementTypes: []types.Type{types.Number, types.Number}}
	indices := optionalMember(ctx.arraySubtype("RegExpIndicesArray", span, false), "groups", byName(span))
	matchArray := func(name string, optional bool) *types.ObjectType {
		t := ctx.arraySubtype(name, types.String, false).
			WithProperty("0", types.String).
			WithProperty("index", types.Number).
			WithProperty("input", types.String)
		t.OptionalProperties["index"], t.OptionalProperties["input"] = optional, optional
		optionalMember(t, "groups", byName(types.String))
		return optionalMember(t, "indices", indices)
	}
	matched, executed := matchArray("RegExpMatchArray", true), matchArray("RegExpExecArray", false)
	for name, t := range map[string]types.Type{
		"RegExpIndicesArray": indices, "RegExpMatchArray": matched, "RegExpExecArray": executed,
	} {
		if err := ctx.DefineTypeAlias(name, t); err != nil {
			return nil, nil, err
		}
	}
	ctx.matchArray, ctx.execArray = matched, executed
	return matched, executed, nil
}

// replaceMethod is String's replace and replaceAll:
//
//	(searchValue: string | RegExp, replaceValue: string): string
//	(searchValue: string | RegExp, replacer: (substring: string, ...args: any[]) => string): string
func replaceMethod() types.Type {
	search := types.NewUnionType(types.String, types.RegExp)
	replacer := types.NewFunctionType(&types.Signature{
		ParameterNames:    []string{"substring", "args"},
		ParameterTypes:    []types.Type{types.String},
		IsVariadic:        true,
		RestParameterType: &types.ArrayType{ElementType: types.Any},
		ReturnType:        types.String,
	})
	return types.NewOverloadedFunctionType([]*types.Signature{
		types.Sig([]types.Type{search, types.String}, types.String),
		types.Sig([]types.Type{search, replacer}, types.String),
	})
}
