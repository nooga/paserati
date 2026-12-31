package types

import "github.com/nooga/paserati/pkg/vm"

// ElementOf is the type of the elements of an array, a tuple or a string, nil
// for any other type.
func ElementOf(t Type) Type {
	switch tt := t.(type) {
	case *ArrayType:
		return tt.ElementType
	case *TupleType:
		elements := append([]Type(nil), tt.ElementTypes...)
		for i, optional := range tt.OptionalElements {
			if optional && i < len(elements) {
				elements[i] = NewUnionType(elements[i], Undefined)
			}
		}
		if rest, ok := tt.RestElementType.(*ArrayType); ok {
			elements = append(elements, rest.ElementType)
		}
		return NewUnionType(elements...)
	case *LiteralType:
		if tt.Value.Type() == vm.TypeString {
			return String
		}
	}
	if t == String {
		return String
	}
	return nil
}

// ElementMethod is method, a member of Array.prototype, for an array of
// element. The members that depend on the element are declared generic in it;
// those with type parameters of their own as well stay as they are.
func ElementMethod(method, element Type) Type {
	g, ok := method.(*GenericType)
	if !ok || element == nil || len(g.TypeParameters) != 1 {
		return method
	}
	return NewInstantiatedType(g, []Type{element}).Substitute()
}

// ArrayHeritage is the array type an interface or class extends
// (`interface Match extends Array<string>`), or nil.
func ArrayHeritage(t Type) Type { return arrayHeritage(t, 0) }

func arrayHeritage(t Type, depth int) Type {
	obj, ok := t.(*ObjectType)
	if !ok || depth > 20 {
		return nil
	}
	for _, base := range obj.Bases() {
		base = resolveBaseType(base)
		inner := base
		if ro, ok := base.(*ReadonlyType); ok {
			inner = ro.InnerType
		}
		switch inner.(type) {
		case *ArrayType, *TupleType:
			return base
		}
		if found := arrayHeritage(base, depth+1); found != nil {
			return found
		}
	}
	return nil
}
