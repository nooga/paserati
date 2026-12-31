package types

// NoteReplacedParams returns sig's ParamOfTypeParam after a substitution that
// replaced its parameter types by now: the positions that named a type
// parameter and no longer do so as they were are added.
func (sig *Signature) NoteReplacedParams(now []Type) uint64 {
	marks := sig.ParamOfTypeParam
	for i, declared := range sig.ParameterTypes {
		if i < len(now) && now[i] != declared && namesTypeParameter(declared) {
			marks |= paramMark(i)
		}
	}
	if rest := sigRestElement(sig); rest != nil && namesTypeParameter(rest) {
		marks |= ^(paramMark(len(sig.ParameterTypes)) - 1)
	}
	return marks
}

func paramMark(i int) uint64 {
	return 1 << min(i, 63)
}

// namesTypeParameter reports whether t is a type parameter, or a union or
// intersection with one in it.
func namesTypeParameter(t Type) bool {
	switch tt := t.(type) {
	case *TypeParameterType, *IndexedAccessType, *ConditionalType:
		return true
	case *UnionType:
		for _, m := range tt.Types {
			if namesTypeParameter(m) {
				return true
			}
		}
	case *IntersectionType:
		for _, m := range tt.Types {
			if namesTypeParameter(m) {
				return true
			}
		}
	}
	return false
}

// callbackParameter is the signature of sig's i-th parameter, of type t, where
// that is a callback: a function type and nothing else but for undefined and
// null, and declared as one. nullable tells which of those two it takes.
func callbackParameter(sig *Signature, i int, t Type) (callback *Signature, nullable [2]bool) {
	if sig.ParamOfTypeParam&paramMark(i) != 0 {
		return nil, nullable
	}
	if u, ok := t.(*UnionType); ok {
		t = nil
		for _, m := range u.Types {
			switch {
			case m == Undefined:
				nullable[0] = true
			case m == Null:
				nullable[1] = true
			case t != nil:
				return nil, nullable
			default:
				t = m
			}
		}
	}
	callback = soleCallSignature(t)
	if callback != nil {
		if _, isPredicate := callback.ReturnType.(*TypePredicateType); isPredicate {
			return nil, nullable
		}
	}
	return callback, nullable
}
