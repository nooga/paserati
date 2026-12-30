package checker

import (
	"maps"

	"github.com/nooga/paserati/pkg/types"
)

// Arrays are built in: their members come from the "array" prototype and an
// element type, not from an interface. A global `interface Array<T> { ... }`
// adds to them all the same, as it does to the lib's.

// arrayInterface is the generic interface iface (Array or ReadonlyArray) the
// program declares in the global scope e, with its members, or nil.
func (e *Environment) arrayInterface(iface string) (*types.GenericType, *types.ObjectType) {
	g, ok := e.typeAliases[iface].(*types.GenericType)
	if !ok || len(g.TypeParameters) != 1 {
		return nil, nil
	}
	body, ok := g.Body.(*types.ObjectType)
	if !ok {
		return nil, nil
	}
	return g, body
}

// declaredArrayMember is the member name the program adds to iface, in the
// form the prototype's own members have: generic in the element type.
func (e *Environment) declaredArrayMember(iface, name string) types.Type {
	g, body := e.arrayInterface(iface)
	if g == nil || body.Props()[name] == nil {
		return nil
	}
	member := body.Props()[name]
	if body.PropertyMentionsThis(name) {
		var self types.Type = &types.ArrayType{ElementType: &types.TypeParameterType{Parameter: g.TypeParameters[0]}}
		if iface == "ReadonlyArray" {
			self = types.NewReadonlyType(self)
		}
		member = types.BindThis(member, self)
	}
	return &types.GenericType{Name: name, TypeParameters: g.TypeParameters, Body: member}
}

// prototypeMembers are the members of a primitive's prototype, with those the
// program adds to arrays: of an array of element when that is known.
func (e *Environment) prototypeMembers(kind string, element types.Type) map[string]types.Type {
	proto, ok := e.primitivePrototypes[kind]
	if !ok {
		return nil
	}
	g, body := e.arrayInterface("Array")
	if kind != "array" || g == nil {
		return proto.Props()
	}
	members := maps.Clone(proto.Props())
	for name := range body.Props() {
		if members[name] != nil {
			continue
		}
		member := e.declaredArrayMember("Array", name)
		if generic, ok := member.(*types.GenericType); ok && element != nil {
			member = types.NewInstantiatedType(generic, []types.Type{element}).Substitute()
		}
		members[name] = member
	}
	return members
}

// onlyMutableArraysHave reports whether a `readonly T[]` lacks the array
// member name: a mutator, or one the program adds to Array alone.
func (c *Checker) onlyMutableArraysHave(name string) bool {
	if readonlyArrayMutators[name] {
		return true
	}
	global := c.globalEnvironment()
	if proto := global.primitivePrototypes["array"]; proto == nil || proto.Props()[name] != nil {
		return false
	}
	return global.declaredArrayMember("Array", name) != nil && global.declaredArrayMember("ReadonlyArray", name) == nil
}

// globalEnvironment is the outermost scope, which has the built-in prototypes.
func (c *Checker) globalEnvironment() *Environment {
	e := c.env
	for e.primitivePrototypes == nil && e.outer != nil {
		e = e.outer
	}
	return e
}

// arrayElement is the type of the elements of t, an array or tuple.
func arrayElement(t types.Type) types.Type {
	switch tt := t.(type) {
	case *types.ArrayType:
		return tt.ElementType
	case *types.TupleType:
		return getTupleElementUnion(tt)
	}
	return types.Any
}
