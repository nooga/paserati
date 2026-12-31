package types

import "slices"

// WithExpandedRest is sig with the elements of a tuple in its rest parameter
// (`...args: [string, number]`) as parameters of their own, or sig itself if
// it has none.
func (sig *Signature) WithExpandedRest() *Signature {
	rest := sig.RestParameterType
	if ro, ok := rest.(*ReadonlyType); ok {
		rest = ro.InnerType
	}
	tuple, ok := rest.(*TupleType)
	if !ok || len(tuple.Variadic) > 0 || len(tuple.Trailing) > 0 {
		return sig
	}
	written := len(sig.ParameterTypes)
	expanded := *sig
	expanded.ParameterNames = nil
	expanded.ParameterTypes = append(slices.Clone(sig.ParameterTypes), tuple.ElementTypes...)
	expanded.OptionalParams = make([]bool, len(expanded.ParameterTypes))
	copy(expanded.OptionalParams[:written], sig.OptionalParams)
	copy(expanded.OptionalParams[written:], tuple.OptionalElements)
	expanded.RestParameterType, expanded.IsVariadic = nil, false
	if tuple.RestElementType != nil {
		expanded.RestParameterType, expanded.IsVariadic = tuple.RestElementType, true
		switch tuple.RestElementType.(type) {
		case *ArrayType, *ReadonlyType, *TypeParameterType:
		default: // the element type alone
			expanded.RestParameterType = &ArrayType{ElementType: tuple.RestElementType}
		}
	}
	return &expanded
}
