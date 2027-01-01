package builtins

import "github.com/nooga/paserati/pkg/types"

// instance is the instance type of the built-in class name, which its own
// initializer gives its members: the classes of the web mention one another
// (a Blob gives an ArrayBuffer, a Response a Blob).
func (ctx *TypeContext) instance(name string) *types.ObjectType {
	if t := ctx.instances[name]; t != nil {
		return t
	}
	if ctx.instances == nil {
		ctx.instances = map[string]*types.ObjectType{}
	}
	t := types.NewObjectType()
	t.DisplayName = name
	ctx.instances[name] = t
	return t
}

// bytesStream is ReadableStream<Uint8Array>.
func (ctx *TypeContext) bytesStream() types.Type {
	return types.NewInstantiatedType(streamTypes(ctx).readable, []types.Type{ctx.instance("Uint8Array")})
}

// promising is the method (): Promise<t>.
func promising(t types.Type) types.Type {
	return types.NewSimpleFunction(nil, promiseOf(t))
}

// withBody gives t, Request or Response, the members of the lib's Body.
func withBody(ctx *TypeContext, t *types.ObjectType) *types.ObjectType {
	return t.
		WithProperty("body", types.NewUnionType(ctx.bytesStream(), types.Null)).
		WithProperty("bodyUsed", types.Boolean).
		WithProperty("arrayBuffer", promising(ctx.instance("ArrayBuffer"))).
		WithProperty("blob", promising(ctx.instance("Blob"))).
		WithProperty("bytes", promising(ctx.instance("Uint8Array"))).
		WithProperty("formData", promising(ctx.instance("FormData"))).
		WithProperty("json", promising(types.Any)).
		WithProperty("text", promising(types.String))
}
