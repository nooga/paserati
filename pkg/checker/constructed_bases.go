package checker

import (
	"github.com/nooga/paserati/pkg/parser"
	"github.com/nooga/paserati/pkg/types"
)

// A class may extend any value its construct signatures make a constructor,
// not only a class: `declare var Box: { new <T>(v: T): Box<T> }` is extended as
// `class B extends Box<string>`.

// extendsConstructorValue reports whether ctor is such a value: an object type
// with construct signatures that no class declaration made.
func extendsConstructorValue(ctor types.Type) (*types.ObjectType, bool) {
	obj, ok := ctor.(*types.ObjectType)
	if !ok || obj.ClassMeta != nil || len(obj.ConstructSigs()) == 0 {
		return nil, false
	}
	return obj, true
}

// constructorForArguments is ctor as `extends ctor<args>` reads it: the
// construct signatures that take that many type arguments, with those filled
// in, beside the static members. It is nil when none does (tsc's
// getInstantiatedConstructorsForTypeArguments).
func (c *Checker) constructorForArguments(ctor *types.ObjectType, args []types.Type, nodes []parser.Expression) *types.ObjectType {
	var sigs []*types.Signature
	generic := false
	for _, sig := range ctor.ConstructSigs() {
		if len(sig.TypeParameters) == 0 {
			if len(args) == 0 {
				sigs = append(sigs, sig)
			}
			continue
		}
		min, max, known := c.signatureTypeArgumentRange(sig)
		if !known || len(args) < min || len(args) > max {
			continue
		}
		generic = true
		solution := make(map[*types.TypeParameter]types.Type, max)
		byName := make(map[string]types.Type, max)
		for i, tp := range sig.TypeParameters {
			var arg types.Type
			if i < len(args) {
				arg = args[i]
			} else {
				arg = c.substituteTypes(c.defaultOf(tp), byName)
			}
			solution[tp], byName[tp.Name] = arg, arg
		}
		if len(sigs) == 0 {
			c.checkExplicitTypeArgConstraints(sig.TypeParameters, nodes, solution)
		}
		own := *sig
		own.TypeParameters = nil
		filled := c.substituteSignatures([]*types.Signature{&own}, byName, make(map[types.Type]types.Type))[0]
		filled.IsAbstract = sig.IsAbstract
		filled.ReturnType = c.constructedInstance(filled.ReturnType)
		sigs = append(sigs, filled)
	}
	if len(sigs) == 0 {
		return nil
	}
	if !generic {
		return ctor
	}
	base := types.NewObjectType()
	base.Materialize()
	for _, name := range ctor.PropertyNames() {
		base.SetProperty(name, ctor.Props()[name])
	}
	base.BaseTypes = ctor.Bases()
	base.ConstructSignatures = sigs
	return base
}

// constructedInstance is a construct signature's return type with the
// reference to a generic interface it may be (`Box<string>`) expanded.
func (c *Checker) constructedInstance(t types.Type) types.Type {
	if resolved := c.resolveStructural(t); resolved != nil {
		return resolved
	}
	return t
}
