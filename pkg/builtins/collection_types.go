package builtins

import "github.com/nooga/paserati/pkg/types"

// defineChaining makes body the body of a generic interface with the method
// name(...params): this, as Map's set and Set's add are in the lib: on a
// subclass it returns the subclass.
func defineChaining(body *types.ObjectType, name string, params ...types.Type) {
	body.IsInterface = true
	body.SetInterfaceProperty(name, types.NewSimpleFunction(params, types.ThisParameter(body)), true, true)
}
