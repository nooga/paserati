package types

import (
	"encoding/binary"
	"math"
	"reflect"
	"slices"

	"github.com/nooga/paserati/pkg/vm"
)

// Substitution copies the instances of a generic it meets, so one type,
// `ZodOptional<ZodString>`, is many objects. The relation remembers the pairs
// it is relating by identity; like tsc, which interns instantiations, it takes
// the instances of one generic with the same arguments for one type.

// instances interns the instances the relation meets.
type instances struct {
	first map[string]Type // the first instance met with a key
	of    map[*ObjectType]Type
	// made are the first instantiations met, by generic and arguments.
	made map[string]*InstantiatedType
}

// maxInterned bounds the instances kept: what is dropped is met again.
const maxInterned = 1 << 15

// identity is the type that stands for t: the first instance met of the same
// generic with the same arguments, or t itself.
func (in *instances) identity(t Type) Type {
	obj, ok := t.(*ObjectType)
	if !ok || obj.Instantiates == nil || obj.Pending || len(obj.GenericArgs) == 0 || len(obj.GenericArgs) != len(obj.Instantiates.TypeParameters) {
		return t
	}
	if done, ok := in.of[obj]; ok {
		return done
	}
	key, ok := in.instanceKey(nil, obj, 0)
	if !ok {
		return t
	}
	if in.of == nil || len(in.of) >= maxInterned {
		in.first, in.of = map[string]Type{}, map[*ObjectType]Type{}
		in.made = nil // its keys name the instances dropped
	}
	first, ok := in.first[string(key)]
	if !ok {
		first = t
		in.first[string(key)] = t
	}
	in.of[obj] = first
	return first
}

// InstanceOf is what inst is an instantiation as, which others of the same
// generic with the same arguments share.
func (r *Relation) InstanceOf(inst *InstantiatedType) Type {
	if inst.substituted != nil {
		return inst.substituted
	}
	in := &r.instances
	key, ok := in.appendKey(nil, inst, 0)
	if !ok {
		return inst.Substitute()
	}
	if first, ok := in.made[string(key)]; ok {
		inst.substituted = first.substituted
		return inst.substituted
	}
	body := inst.Substitute()
	if in.made == nil || len(in.made) >= maxInterned {
		in.made = map[string]*InstantiatedType{}
	}
	in.made[string(key)] = inst // (its arguments stay alive, so the key does too)
	return body
}

// TypeKey identifies t for as long as t is alive: equal keys are of types made
// of the same parts. ok is false when t is too much to look at.
func (r *Relation) TypeKey(t Type) (key string, ok bool) {
	k, ok := r.instances.appendKey(nil, t, 0)
	return string(k), ok
}

func (in *instances) instanceKey(key []byte, obj *ObjectType, depth int) ([]byte, bool) {
	key = appendPointer(append(key, 'I'), obj.Instantiates)
	for _, a := range obj.GenericArgs {
		var ok bool
		if key, ok = in.appendKey(key, a, depth+1); !ok {
			return nil, false
		}
	}
	return append(key, ';'), true
}

// appendKey adds what identifies t to key: its address, or its parts where
// equal types are made afresh. ok is false when that is too much to look at.
func (in *instances) appendKey(key []byte, t Type, depth int) (_ []byte, ok bool) {
	if t == nil || depth > 6 {
		return nil, false
	}
	parts := func(tag byte, ts []Type) ([]byte, bool) {
		key = append(key, tag)
		for _, m := range ts {
			var ok bool
			if key, ok = in.appendKey(key, m, depth+1); !ok {
				return nil, false
			}
		}
		return append(key, ';'), true
	}
	switch tt := t.(type) {
	case *ObjectType:
		if tt.Instantiates != nil && !tt.Pending && len(tt.GenericArgs) == len(tt.Instantiates.TypeParameters) {
			if done, ok := in.of[tt]; ok {
				return appendPointer(append(key, 'P'), done), true
			}
			return in.instanceKey(key, tt, depth)
		}
	case *TypeParameterType:
		if tt.Parameter != nil && tt.ThisOf == nil {
			return appendPointer(append(key, 'T'), tt.Parameter), true
		}
	case *LiteralType:
		switch {
		case tt.Value.Type() == vm.TypeString:
			s := tt.Value.AsString()
			return append(binary.AppendUvarint(append(key, 'S'), uint64(len(s))), s...), true
		case tt.Value.IsNumber():
			return binary.BigEndian.AppendUint64(append(key, 'N'), math.Float64bits(tt.Value.ToFloat())), true
		}
	case *InstantiatedType:
		key = appendPointer(append(key, 'G'), tt.Generic)
		return parts('(', tt.TypeArguments)
	case *ArrayType:
		return parts('A', []Type{tt.ElementType})
	case *ReadonlyType:
		return parts('R', []Type{tt.InnerType})
	case *TupleType:
		if tt.RestElementType == nil && len(tt.Trailing) == 0 && len(tt.Variadic) == 0 && !slices.Contains(tt.OptionalElements, true) {
			return parts('L', tt.ElementTypes)
		}
	case *UnionType:
		return parts('U', tt.Types)
	case *IntersectionType:
		return parts('X', tt.Types)
	}
	return appendPointer(append(key, 'P'), t), true
}

func appendPointer(key []byte, p any) []byte {
	return binary.BigEndian.AppendUint64(key, uint64(reflect.ValueOf(p).Pointer()))
}
