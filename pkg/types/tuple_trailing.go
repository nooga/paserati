package types

// WithoutTrailing matches the elements a tuple pattern has after its rest
// element with the last elements of source. It returns both tuples without
// them, and the pairs to relate; ok is false when source has no such
// elements. A rest or an optional element in source never stands for a
// required one (tsc's "Source provides no match for required element").
func (tt *TupleType) WithoutTrailing(source *TupleType) (src, target *TupleType, pairs [][2]Type, ok bool) {
	rest := *tt
	rest.Trailing = nil
	start := len(source.ElementTypes) - len(tt.Trailing)
	if source.RestElementType != nil || start < len(tt.ElementTypes) {
		return nil, nil, nil, false
	}
	for i, t := range tt.Trailing {
		at := start + i
		if at < len(source.OptionalElements) && source.OptionalElements[at] {
			return nil, nil, nil, false
		}
		pairs = append(pairs, [2]Type{source.ElementTypes[at], t})
	}
	cp := *source
	cp.ElementTypes = source.ElementTypes[:start:start]
	if len(cp.OptionalElements) > start {
		cp.OptionalElements = cp.OptionalElements[:start:start]
	}
	return &cp, &rest, pairs, true
}

// MapTypes returns ts with f applied to each, nil for none.
func MapTypes(ts []Type, f func(Type) Type) []Type {
	if ts == nil {
		return nil
	}
	out := make([]Type, len(ts))
	for i, t := range ts {
		out[i] = f(t)
	}
	return out
}
