package builtins

import "github.com/nooga/paserati/pkg/types"

// makeErrorOptions is interface ErrorOptions { cause?: unknown }.
func makeErrorOptions() *types.ObjectType {
	t := optionalMember(types.NewObjectType(), "cause", types.Unknown)
	t.IsInterface = true
	t.DisplayName = "ErrorOptions"
	return t
}

// errorOptionsType is the ErrorOptions the Error initializer declared.
func errorOptionsType(ctx *TypeContext) types.Type {
	if ctx.GetType != nil {
		if t, ok := ctx.GetType("ErrorOptions"); ok && t != nil {
			return t
		}
	}
	return makeErrorOptions()
}

// makeErrorInstance is the shape of an Error:
//
//	interface Error { name: string; message: string; stack?: string; cause?: unknown }
func makeErrorInstance() *types.ObjectType {
	t := types.NewObjectType().
		WithProperty("name", types.String).
		WithProperty("message", types.String)
	optionalMember(t, "stack", types.String)
	optionalMember(t, "cause", types.Unknown)
	return t.WithProperty("toString", types.NewSimpleFunction(nil, types.String))
}

// makeErrorConstructor is the constructor of an error class whose own
// parameters, before the message, are params:
//
//	new (...params, message?: string, options?: ErrorOptions): instance
//	new (...params, message?: string): instance
//
// and the same called without new; an ErrorConstructor's static members too.
func makeErrorConstructor(instance *types.ObjectType, options types.Type, params ...types.Type) *types.ObjectType {
	signature := func(more ...types.Type) *types.Signature {
		all := append(append([]types.Type(nil), params...), more...)
		optional := make([]bool, len(all))
		for i := len(params); i < len(all); i++ {
			optional[i] = true
		}
		return types.SigOptional(all, instance, optional)
	}
	ctor := types.NewObjectType()
	for _, sig := range []*types.Signature{signature(types.String, options), signature(types.String)} {
		ctor.WithCallSignature(sig).WithConstructSignature(sig)
	}
	return ctor.
		WithProperty("isError", types.NewFunctionType(&types.Signature{
			ParameterNames: []string{"error"},
			ParameterTypes: []types.Type{types.Unknown},
			ReturnType:     &types.TypePredicateType{ParameterName: "error", Type: makeErrorInterface()},
		})).
		WithProperty("captureStackTrace", types.NewOptionalFunction([]types.Type{types.Any, types.Any}, types.Void, []bool{false, true})).
		WithProperty("prototype", instance)
}

func makeErrorInterface() *types.ObjectType {
	t := makeErrorInstance()
	t.LibName = "Error"
	return t
}

// defineErrorType declares the error class name and its instances.
func defineErrorType(ctx *TypeContext, name string) error {
	instance := makeErrorInstance()
	instance.LibName = name
	return ctx.DefineGlobal(name, makeErrorConstructor(instance, errorOptionsType(ctx)))
}
