package types

// IsComparable is TypeScript's comparable relation, which comparison operators
// and type assertions use. It is assignability, loosened: a union source needs
// only one comparable constituent, primitives relate in either direction,
// optionality does not matter, and signatures are compared with their type
// parameters erased. Types whose structure is not modelled here (mapped and
// conditional types, ...) are treated as comparable, so that a pair is only
// rejected when it is clearly unrelated.
func (r *Relation) IsComparable(source, target Type) bool {
	return r.comparable(source, target, 0)
}

func (r *Relation) comparable(s, t Type, depth int) bool {
	if s == nil || t == nil || depth > 6 {
		return true
	}
	if t == Never {
		return s == Never || s == Any
	}
	// unknown is a simple type every type relates to, and simple types are
	// comparable in either direction.
	if s == Any || t == Any || s == Unknown || t == Unknown || s == Never {
		return true
	}
	if _, isParam := t.(*TypeParameterType); s == NonPrimitive && !isParam && r.isAssignable(t, NonPrimitive) {
		return true // simple as well: any object type relates to object
	}
	if sp, ok := s.(*TypeParameterType); ok {
		return r.comparableTypeParameter(sp, t, depth)
	}
	if su, ok := s.(*UnionType); ok {
		for _, m := range su.Types {
			if r.comparable(m, t, depth+1) {
				return true
			}
		}
		return false
	}
	if r.isAssignable(s, t) {
		return true
	}
	if isLeafType(s) && isLeafType(t) {
		return r.isAssignable(t, s)
	}
	if tu, ok := t.(*UnionType); ok {
		for _, m := range tu.Types {
			if r.comparable(s, m, depth+1) {
				return true
			}
		}
		return false
	}
	if ti, ok := t.(*IntersectionType); ok {
		for _, m := range ti.Types {
			if !r.comparable(s, m, depth+1) {
				return false
			}
		}
		return true
	}
	if si, ok := s.(*IntersectionType); ok {
		// Against a primitive, T & number compares as T's constraint does.
		if isLeafType(t) {
			if constrained := intersectionOfConstraints(si); constrained != nil {
				return r.comparable(constrained, t, depth+1) || r.comparable(t, constrained, depth+1)
			}
		}
		for _, m := range si.Types {
			if r.comparable(m, t, depth+1) {
				return true
			}
		}
		merged := mergeIntersectionObjects(si)
		if merged == nil {
			return !isLeafType(t)
		}
		s = merged
	}
	if _, ok := t.(*TypeParameterType); ok {
		return !isSimpleStructure(s)
	}
	if !isSimpleStructure(s) || !isSimpleStructure(t) {
		return true
	}
	switch sv := s.(type) {
	case *ArrayType:
		if tv, ok := t.(*ArrayType); ok {
			return r.comparable(sv.ElementType, tv.ElementType, depth+1)
		}
		if tv, ok := t.(*TupleType); ok {
			for _, e := range tv.ElementTypes {
				if !r.comparable(sv.ElementType, e, depth+1) {
					return false
				}
			}
			return true
		}
	case *TupleType:
		if tv, ok := t.(*ArrayType); ok {
			// The tuple's element type is the union of its elements'.
			if len(sv.ElementTypes) == 0 {
				return true
			}
			for _, e := range sv.ElementTypes {
				if r.comparable(e, tv.ElementType, depth+1) {
					return true
				}
			}
			return sv.RestElementType != nil
		}
		if tv, ok := t.(*TupleType); ok {
			if len(sv.ElementTypes) != len(tv.ElementTypes) && sv.RestElementType == nil && tv.RestElementType == nil {
				return false
			}
			for i := 0; i < len(sv.ElementTypes) && i < len(tv.ElementTypes); i++ {
				if !r.comparable(sv.ElementTypes[i], tv.ElementTypes[i], depth+1) {
					return false
				}
			}
			return true
		}
	case *ObjectType:
		if tv, ok := t.(*ObjectType); ok {
			return r.comparableObjects(sv, tv, depth)
		}
	}
	return false
}

// comparableTypeParameter relates a type parameter: to another one only when
// it extends it, directly or through other parameters, and otherwise through
// its constraint (unknown when it has none).
func (r *Relation) comparableTypeParameter(s *TypeParameterType, t Type, depth int) bool {
	if tp, ok := t.(*TypeParameterType); ok && sameTypeParam(s, tp) {
		return true
	}
	if s.Parameter == nil {
		return true
	}
	constraint := typeParameterConstraint(s)
	if tu, ok := t.(*UnionType); ok {
		for _, m := range tu.Types {
			if r.comparable(s, m, depth+1) {
				return true
			}
		}
		return false
	}
	if _, ok := t.(*TypeParameterType); ok {
		return constraint != nil && mentionsBareTypeParameter(constraint) && r.comparable(constraint, t, depth+1)
	}
	return constraint == nil || r.comparable(constraint, t, depth+1)
}

// intersectionOfConstraints replaces the type parameters of an intersection by
// their constraints. It returns nil when there are none, or when the result
// is still an intersection.
func intersectionOfConstraints(si *IntersectionType) Type {
	members := make([]Type, len(si.Types))
	changed := false
	for i, m := range si.Types {
		members[i] = m
		if tp, ok := m.(*TypeParameterType); ok && tp.Parameter != nil {
			changed = true
			if members[i] = typeParameterConstraint(tp); members[i] == nil {
				members[i] = Unknown
			}
		}
	}
	if !changed {
		return nil
	}
	constrained := NewIntersectionType(members...)
	if _, ok := constrained.(*IntersectionType); ok {
		return nil
	}
	return constrained
}

// mentionsBareTypeParameter reports whether t is a type parameter or a union
// that has one as a constituent.
func mentionsBareTypeParameter(t Type) bool {
	if u, ok := t.(*UnionType); ok {
		for _, m := range u.Types {
			if mentionsBareTypeParameter(m) {
				return true
			}
		}
		return false
	}
	_, ok := t.(*TypeParameterType)
	return ok
}

// isSimpleStructure reports whether a type's structure is modelled well
// enough to reject a comparison on.
func isSimpleStructure(t Type) bool {
	switch t.(type) {
	case *Primitive, *LiteralType, *EnumMemberType, *ArrayType, *TupleType, *ObjectType:
		return true
	}
	return false
}

// comparableObjects relates two object types: every property of the target
// must exist in the source (unless optional) and be comparable, and so must
// its signatures and index signatures.
func (r *Relation) comparableObjects(s, t *ObjectType, depth int) bool {
	sProps := s.GetEffectiveProperties()
	for name, tp := range t.GetEffectiveProperties() {
		// Private and protected members are nominal for comparability too.
		if declaring, ok := nonPublicMemberOwner(t, name, 0); ok && !classDerivesFrom(s, declaring, 0) {
			return false
		}
		sp, ok := sProps[name]
		if !ok {
			if t.IsPropertyOptional(name) {
				continue
			}
			return false
		}
		if r.StrictNullChecks {
			if s.IsPropertyOptional(name) {
				sp = NewUnionType(sp, Undefined)
			}
			if t.IsPropertyOptional(name) {
				tp = NewUnionType(tp, Undefined)
			}
		}
		if !r.comparable(sp, tp, depth+1) {
			return false
		}
	}
	return r.comparableSignatureSets(s.CallSigs(), t.CallSigs(), depth) &&
		r.comparableSignatureSets(s.ConstructSigs(), t.ConstructSigs(), depth) &&
		r.indexSignaturesRelatedBy(s, t, sProps, func(a, b Type) bool { return r.comparable(a, b, depth+1) })
}

// comparableSignatureSets requires a comparable source signature for every
// target signature.
func (r *Relation) comparableSignatureSets(source, target []*Signature, depth int) bool {
	for _, ts := range target {
		matched := false
		for _, ss := range source {
			if r.comparableSignatures(r.eraseSignature(ss), r.eraseSignature(ts), depth) {
				matched = true
				break
			}
		}
		if !matched {
			return false
		}
	}
	return true
}

// comparableSignatures is compareSignaturesRelated for the comparable
// relation: the source may not require more arguments than the target
// supplies, parameters are compared from target to source (in either
// direction for methods), and the returns must be comparable.
func (r *Relation) comparableSignatures(s, t *Signature, depth int) bool {
	if t.RestParameterType == nil && sigMinArgs(s) > len(t.ParameterTypes) {
		return false
	}
	strict := r.StrictFunctionTypes && t.StrictVariance
	related := func(sp, tp Type) bool {
		return sp == nil || tp == nil || r.comparable(tp, sp, depth+1) || !strict && r.comparable(sp, tp, depth+1)
	}
	n := max(len(s.ParameterTypes), len(t.ParameterTypes))
	for i := 0; i < n; i++ {
		if !related(r.sigTypeAtPosition(s, i), r.sigTypeAtPosition(t, i)) {
			return false
		}
	}
	if s.RestParameterType != nil && t.RestParameterType != nil && !related(sigRestElement(s), sigRestElement(t)) {
		return false
	}
	if t.ReturnType == Void || t.ReturnType == nil || s.ReturnType == nil {
		return true
	}
	return r.comparable(s.ReturnType, t.ReturnType, depth+1)
}

func isLeafType(t Type) bool {
	switch t.(type) {
	case *Primitive, *LiteralType, *EnumMemberType:
		return true
	}
	return false
}

// IsIdenticalType approximates TypeScript's identity relation (used for
// "subsequent variable declarations must have the same type"): the types are
// assignable in both directions, with any and unknown identical only to
// themselves.
func (r *Relation) IsIdenticalType(a, b Type) bool {
	if a == b {
		return true
	}
	if a == nil || b == nil {
		return false
	}
	if a == Any || b == Any || a == Unknown || b == Unknown {
		return false
	}
	return r.isAssignable(a, b) && r.isAssignable(b, a)
}
