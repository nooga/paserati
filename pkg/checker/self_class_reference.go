package checker

import "github.com/nooga/paserati/pkg/types"

// defaultedSelfReference is the type a generic class's name stands for inside
// the class itself when it is written without type arguments: in
// `class Box<T = string> { next: Box }`, Box<string>. A class with a type
// parameter that has no default needs its arguments, so ref stays.
func (c *Checker) defaultedSelfReference(ref *types.ForwardReferenceType) types.Type {
	if len(ref.TypeParameters) == 0 {
		return ref
	}
	args := make([]types.Type, len(ref.TypeParameters))
	solved := make(map[*types.TypeParameter]types.Type, len(args))
	for i, tp := range ref.TypeParameters {
		if tp.Default == nil {
			return ref
		}
		// A default may name the parameters before it (`<T, R = T>`).
		sig := c.substituteTypeParameters(&types.Signature{ParameterTypes: []types.Type{tp.Default}}, solved)
		args[i] = sig.ParameterTypes[0]
		solved[tp] = args[i]
	}
	return &types.ParameterizedForwardReferenceType{
		ClassName:     ref.ClassName,
		TypeArguments: args,
		Scope:         c.valueScope(),
	}
}

// settledClassReference is the instance type t names when t is a reference a
// generic class made to itself (the `o` of `each(cb: (o: Box<string>) =>
// void)`) and the class is declared by now, else t. A reference relates to
// any type, so a value must not keep it as its type.
func (c *Checker) settledClassReference(t types.Type) types.Type {
	ref, ok := t.(*types.ParameterizedForwardReferenceType)
	if !ok || c.classIsOpen(ref.ClassName) {
		return t
	}
	if inst, ok := c.resolveParameterizedForwardReference(ref).(*types.ObjectType); ok {
		return inst
	}
	return t
}
