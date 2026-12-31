package checker

import (
	"github.com/nooga/paserati/pkg/parser"
	"github.com/nooga/paserati/pkg/types"
	"github.com/nooga/paserati/pkg/vm"
)

// A property with a getter and a setter has two types: reading gives what the
// getter returns, writing takes what the setter does (tsc's
// getWriteTypeOfSymbol).

// setAccessorWriteType records write as what obj.name takes, when that is not
// what it reads as.
func (c *Checker) setAccessorWriteType(obj *types.ObjectType, name string, write types.Type) {
	read := obj.Props()[name]
	if read == nil || write == nil || read == write {
		return
	}
	obj.SetWriteType(name, write)
}

// setterTakes is the parameter type of the setter with the signature type fn,
// or nil when params leave it to the getter.
func setterTakes(fn types.Type, params []*parser.Parameter) types.Type {
	if len(params) == 0 || params[0] == nil || params[0].TypeAnnotation == nil {
		return nil
	}
	if obj, ok := fn.(*types.ObjectType); ok && len(obj.CallSigs()) > 0 {
		if sig := obj.CallSigs()[0]; len(sig.ParameterTypes) > 0 {
			return sig.ParameterTypes[0]
		}
	}
	return nil
}

// assignmentWriteType is what may be assigned to target, a property access,
// when that is not what reading it gives; otherwise nil.
func (c *Checker) assignmentWriteType(target parser.Expression) types.Type {
	var object parser.Expression
	var name string
	switch t := target.(type) {
	case *parser.MemberExpression:
		if t.Property == nil {
			return nil
		}
		object, name = t.Object, c.extractPropertyName(t.Property)
	case *parser.IndexExpression:
		if write := c.elementWriteType(t); write != nil {
			return write
		}
		switch key := t.Index.GetComputedType().(type) {
		case *types.EnumMemberType:
			name, _ = key.Value.(string)
		case *types.LiteralType:
			if key.Value.Type() == vm.TypeString {
				name = key.Value.ToString()
			}
		}
		if name == "" {
			return nil
		}
		object = t.Left
	default:
		return nil
	}
	if object.GetComputedType() == nil {
		c.visit(object) // a narrowed access was typed without its object
	}
	if write, differs := c.propertyWriteType(object.GetComputedType(), name, 0); differs {
		return c.bindReceiver(write, object.GetComputedType())
	}
	return nil
}

// propertyWriteType is the type property name of t takes, and whether a
// setter makes that another type than it reads as. The type is nil when t has
// no such property.
func (c *Checker) propertyWriteType(t types.Type, name string, depth int) (types.Type, bool) {
	if t == nil || depth > 10 {
		return nil, false
	}
	switch tt := c.apparentType(t).(type) {
	case *types.ObjectType:
		if read, own := tt.Props()[name]; own {
			if write := tt.PropWriteTypes()[name]; write != nil {
				return write, true
			}
			return read, false
		}
		for _, base := range tt.Bases() {
			if write, differs := c.propertyWriteType(base, name, depth+1); write != nil {
				return write, differs
			}
		}
	case *types.UnionType:
		return c.memberWriteTypes(tt.Types, name, depth, types.NewUnionType)
	case *types.IntersectionType:
		return c.memberWriteTypes(tt.Types, name, depth, types.NewIntersectionType)
	}
	return nil, false
}

func (c *Checker) memberWriteTypes(members []types.Type, name string, depth int, join func(...types.Type) types.Type) (types.Type, bool) {
	var writes []types.Type
	differs := false
	for _, m := range members {
		write, d := c.propertyWriteType(m, name, depth+1)
		if write != nil {
			writes = append(writes, write)
			differs = differs || d
		}
	}
	if !differs {
		return nil, false
	}
	return join(writes...), true
}
