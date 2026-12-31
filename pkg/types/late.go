package types

// LateType stands for a type that is worked out only once the variable it
// depends on has one: what `get next() { return Node.optional(); }` returns, in
// the initializer of Node. tsc computes a member's type when something asks
// for it; here the member holds a LateType until then, and ReplaceLate puts
// the type in its place.
type LateType struct {
	// Resolve is the type, or nil while it cannot be told yet.
	Resolve func() Type
	// Known is the type once Resolve has told it.
	Known Type
}

func (l *LateType) String() string {
	if l.Known != nil {
		return l.Known.String()
	}
	return "..."
}

func (l *LateType) Equals(other Type) bool { return Type(l) == other }

func (l *LateType) typeNode() {}

// Unwrap is the type t stands for when t is a LateType that is known by now,
// else t.
func Unwrap(t Type) Type {
	for {
		late, ok := t.(*LateType)
		if !ok {
			return t
		}
		if late.Known == nil {
			late.Known = late.Resolve()
		}
		if late.Known == nil {
			return t
		}
		t = late.Known
	}
}

func isLate(t Type) bool {
	_, late := t.(*LateType)
	return late
}

// lateReplacer walks types and changes them in place.
type lateReplacer struct {
	known map[*LateType]Type
	seen  map[Type]bool
}

// ReplaceLate puts the types in known where roots hold their LateType, as
// far as members have been filled in. Types are changed in place, so whoever
// else holds them sees the change.
func ReplaceLate(roots []Type, known map[*LateType]Type) {
	r := &lateReplacer{known: known, seen: map[Type]bool{}}
	for _, t := range roots {
		r.walk(t)
	}
	for _, t := range known {
		r.walk(t)
	}
}

// at is what belongs where t is.
func (r *lateReplacer) at(t Type) Type {
	for {
		late, ok := t.(*LateType)
		if !ok || r.known[late] == nil {
			break
		}
		t = r.known[late]
	}
	r.walk(t)
	return t
}

func (r *lateReplacer) list(ts []Type) (changed bool) {
	for i, t := range ts {
		if n := r.at(t); n != t {
			ts[i], changed = n, true
		}
	}
	return changed
}

func (r *lateReplacer) byName(m map[string]Type) {
	for name, t := range m {
		if n := r.at(t); n != t {
			m[name] = n
		}
	}
}

func (r *lateReplacer) signatures(sigs []*Signature) {
	for _, sig := range sigs {
		if sig == nil {
			continue
		}
		r.list(sig.ParameterTypes)
		sig.ReturnType = r.optional(sig.ReturnType)
		sig.RestParameterType = r.optional(sig.RestParameterType)
		sig.ThisType = r.optional(sig.ThisType)
	}
}

func (r *lateReplacer) optional(t Type) Type {
	if t == nil {
		return nil
	}
	return r.at(t)
}

func (r *lateReplacer) walk(t Type) {
	switch t.(type) {
	case nil, *Primitive, *LiteralType, *LateType, *TypeParameterType:
		return
	}
	if r.seen[t] {
		return
	}
	r.seen[t] = true
	switch tt := t.(type) {
	case *ObjectType:
		r.list(tt.GenericArgs)
		if tt.lazy != nil {
			r.byName(tt.lazySubstitution)
			if tt.lazySource != nil {
				r.walk(tt.lazySource)
			}
			return
		}
		r.byName(tt.Properties)
		r.byName(tt.WriteTypes)
		r.signatures(tt.CallSignatures)
		r.signatures(tt.ConstructSignatures)
		for _, idx := range tt.IndexSignatures {
			idx.ValueType = r.optional(idx.ValueType)
		}
		r.list(tt.BaseTypes)
	case *ArrayType:
		tt.ElementType = r.optional(tt.ElementType)
	case *ReadonlyType:
		tt.InnerType = r.optional(tt.InnerType)
	case *UnionType:
		if r.list(tt.Types) {
			if flat, ok := NewUnionType(tt.Types...).(*UnionType); ok {
				tt.Types = flat.Types
			}
		}
	case *IntersectionType:
		r.list(tt.Types)
	case *TupleType:
		r.list(tt.ElementTypes)
		r.list(tt.Trailing)
		tt.RestElementType = r.optional(tt.RestElementType)
	case *InstantiatedType:
		r.list(tt.TypeArguments)
	case *MappedType:
		tt.ConstraintType = r.optional(tt.ConstraintType)
		tt.ValueType = r.optional(tt.ValueType)
	case *ConditionalType:
		tt.CheckType = r.optional(tt.CheckType)
		tt.ExtendsType = r.optional(tt.ExtendsType)
		tt.TrueType = r.optional(tt.TrueType)
		tt.FalseType = r.optional(tt.FalseType)
	case *IndexedAccessType:
		tt.ObjectType = r.optional(tt.ObjectType)
		tt.IndexType = r.optional(tt.IndexType)
	case *KeyofType:
		tt.OperandType = r.optional(tt.OperandType)
	}
}
