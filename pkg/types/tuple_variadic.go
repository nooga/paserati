package types

// TupleElement is an element of a tuple type as it is written: `A`, `A?` or
// the spread `...A`.
type TupleElement struct {
	Type     Type
	Optional bool
	Spread   bool
}

// MaxTupleUnion is the size of a cross product tsc refuses (TS2590). Unions
// are built by comparing members, so beyond maxTupleUnionBuilt the tuple is
// approximated by any[].
const (
	MaxTupleUnion      = 100000
	maxTupleUnionBuilt = 1000
)

// TupleUnionSize is how many tuples spreading the unions among elements makes.
func TupleUnionSize(elements []TupleElement, resolve func(Type) (Type, bool)) int {
	size := 1
	for _, e := range elements {
		if !e.Spread {
			continue
		}
		if t, _ := resolve(e.Type); t != nil {
			if u, ok := t.(*UnionType); ok {
				size *= len(u.Types)
			}
		}
		if size >= MaxTupleUnion {
			break
		}
	}
	return size
}

// NewVariadicTuple is the tuple type of elements, normalized as tsc's
// createNormalizedTupleType does: a spread tuple contributes its elements, a
// spread array is the rest element and a spread union makes a union of
// tuples. A spread that depends on a type parameter stays in Variadic, to be
// looked at again when it is substituted.
//
// resolve gives a spread's type as far as it is known, and whether it still
// depends on a type parameter.
func NewVariadicTuple(elements []TupleElement, resolve func(Type) (t Type, generic bool)) Type {
	if TupleUnionSize(elements, resolve) > maxTupleUnionBuilt {
		return &ArrayType{ElementType: Any}
	}
	return variadicTuple(elements, resolve)
}

func variadicTuple(elements []TupleElement, resolve func(Type) (Type, bool)) Type {
	var out []TupleElement // Spread marks a rest element here, or a generic spread
	generic := map[int]bool{}
	for i, e := range elements {
		if !e.Spread {
			out = append(out, e)
			continue
		}
		t, isGeneric := resolve(e.Type)
		if ro, ok := t.(*ReadonlyType); ok {
			t = ro.InnerType
		}
		if u, ok := t.(*UnionType); ok && !isGeneric {
			members := make([]Type, len(u.Types))
			for j, m := range u.Types {
				with := append(append([]TupleElement(nil), elements[:i]...), TupleElement{Type: m, Spread: true})
				members[j] = variadicTuple(append(with, elements[i+1:]...), resolve)
			}
			return NewUnionType(members...)
		}
		switch tt := t.(type) {
		case *TupleType:
			switch {
			case tt.Variadic != nil:
				for _, inner := range tt.Variadic {
					if inner.Spread {
						generic[len(out)] = true
					}
					out = append(out, inner)
				}
				continue
			case len(tt.Trailing) == 0:
				for j, et := range tt.ElementTypes {
					out = append(out, TupleElement{Type: et, Optional: j < len(tt.OptionalElements) && tt.OptionalElements[j]})
				}
				if tt.RestElementType != nil {
					out = append(out, TupleElement{Type: elementOfRest(tt.RestElementType), Spread: true})
				}
				continue
			}
		case *ArrayType:
			if !isGeneric {
				out = append(out, TupleElement{Type: tt.ElementType, Spread: true})
				continue
			}
		}
		if t == Never {
			return Never
		}
		if isGeneric {
			generic[len(out)] = true
			out = append(out, TupleElement{Type: t, Spread: true})
			continue
		}
		out = append(out, TupleElement{Type: Any, Spread: true})
	}
	if len(generic) > 0 {
		for i := range out {
			if out[i].Spread && !generic[i] {
				out[i].Type = &ArrayType{ElementType: out[i].Type}
			}
		}
		return approximateVariadic(out)
	}
	return fixedTuple(out)
}

// approximateVariadic is a tuple with generic spreads: what relates to other
// types is its elements before the first spread, with any[] for the others.
// FIXME: tsc relates generic spreads by identity.
func approximateVariadic(elements []TupleElement) Type {
	tt := &TupleType{Variadic: elements, RestElementType: &ArrayType{ElementType: Any}}
	for i, e := range elements {
		if !e.Spread {
			continue
		}
		if i == len(elements)-1 {
			for _, fixed := range elements[:i] {
				tt.ElementTypes = append(tt.ElementTypes, fixed.Type)
				tt.OptionalElements = append(tt.OptionalElements, fixed.Optional)
			}
		}
		break
	}
	return tt
}

// fixedTuple is the tuple of elements without generic spreads, a Spread one
// being the rest element of its type.
func fixedTuple(elements []TupleElement) Type {
	lastRequired, firstRest, lastOpen := -1, -1, -1
	for i, e := range elements {
		switch {
		case e.Spread:
			if firstRest < 0 {
				firstRest = i
			}
			lastOpen = i
		case e.Optional:
			lastOpen = i
		default:
			lastRequired = i
		}
	}
	tt := &TupleType{ElementTypes: []Type{}}
	end := len(elements)
	if firstRest >= 0 {
		end = firstRest
	}
	for i, e := range elements[:end] {
		t := e.Type
		optional := e.Optional && i > lastRequired
		if e.Optional && !optional {
			t = NewUnionType(t, Undefined)
		}
		tt.ElementTypes = append(tt.ElementTypes, t)
		tt.OptionalElements = append(tt.OptionalElements, optional)
	}
	if firstRest < 0 {
		return tt
	}
	if lastRequired > lastOpen {
		// FIXME: elements after the rest are only modelled in patterns.
		return &ArrayType{ElementType: Any}
	}
	rest := make([]Type, 0, lastOpen-firstRest+1)
	for _, e := range elements[firstRest : lastOpen+1] {
		rest = append(rest, e.Type)
		if e.Optional {
			rest = append(rest, Undefined)
		}
	}
	tail := &ArrayType{ElementType: NewUnionType(rest...)}
	if len(tt.ElementTypes) == 0 {
		return tail
	}
	tt.RestElementType = tail
	return tt
}

func elementOfRest(rest Type) Type {
	if arr, ok := rest.(*ArrayType); ok {
		return arr.ElementType
	}
	return Any
}

// MapVariadic is the tuple with f applied to its written elements.
func (tt *TupleType) MapVariadic(f func(Type) Type, resolve func(Type) (Type, bool)) Type {
	elements := make([]TupleElement, len(tt.Variadic))
	for i, e := range tt.Variadic {
		e.Type = f(e.Type)
		elements[i] = e
	}
	return NewVariadicTuple(elements, resolve)
}

// VariadicTypes are the types of the written elements of a tuple with
// generic spreads.
func (tt *TupleType) VariadicTypes() []Type {
	out := make([]Type, len(tt.Variadic))
	for i, e := range tt.Variadic {
		out[i] = e.Type
	}
	return out
}

// plainArray is the array type a tuple of nothing but a rest element is.
func plainArray(t Type) Type {
	if tt, ok := t.(*TupleType); ok && len(tt.ElementTypes) == 0 && len(tt.Trailing) == 0 {
		if arr, ok := tt.RestElementType.(*ArrayType); ok {
			return arr
		}
	}
	return t
}

// resolveNoSpread leaves everything but arrays and tuples for the checker.
func resolveNoSpread(t Type) (Type, bool) {
	inner := t
	if ro, ok := t.(*ReadonlyType); ok {
		inner = ro.InnerType
	}
	switch inner.(type) {
	case *ArrayType, *TupleType:
		return t, false
	}
	return t, t != Any && t != Never
}
