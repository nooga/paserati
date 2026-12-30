package types

import (
	"fmt"
	"strings"
)

// --- Array Types ---

// ArrayType represents the type of an array.
type ArrayType struct {
	ElementType Type
}

func (at *ArrayType) String() string {
	elemTypeStr := "<nil>"
	if at.ElementType != nil { // Add nil check
		elemTypeStr = at.ElementType.String()
		switch elem := at.ElementType.(type) {
		case *UnionType, *IntersectionType:
			if TypeAliasOf(elem) == nil {
				elemTypeStr = "(" + elemTypeStr + ")"
			}
		case *ObjectType:
			if elem.IsCallable() && len(elem.Props()) == 0 && elem.DisplayName == "" && elem.GenericName == "" {
				elemTypeStr = "(" + elemTypeStr + ")"
			}
		}
	}
	return fmt.Sprintf("%s[]", elemTypeStr)
}
func (at *ArrayType) typeNode() {}
func (at *ArrayType) Equals(other Type) bool {
	return at.equalsIn(other, nil)
}

func (at *ArrayType) equalsIn(other Type, s *equalsState) bool {
	otherAt, ok := other.(*ArrayType)
	if !ok {
		return false // Not an ArrayType
	}
	if at == nil || otherAt == nil {
		return at == otherAt // Both must be nil or non-nil
	}
	// Check element type equality
	if (at.ElementType == nil) != (otherAt.ElementType == nil) {
		return false
	} // One nil, one not
	if at.ElementType != nil && !equalsIn(at.ElementType, otherAt.ElementType, s) {
		return false // Element types differ
	}
	return true
}

// --- Tuple Types ---

// TupleType represents a tuple type with fixed-length, ordered elements.
// Design mirrors FunctionType's parameter structure for compatibility with spread syntax.
type TupleType struct {
	ElementTypes     []Type // Types of each tuple element (like ParameterTypes in FunctionType)
	OptionalElements []bool // Which elements are optional [string, number?] (like OptionalParams in FunctionType)
	RestElementType  Type   // Type for rest elements [string, ...number[]] (like RestParameterType in FunctionType)
	// Trailing are required elements after the rest: [...any[], infer L].
	// Only the pattern of a conditional type has them; elsewhere such a
	// tuple is still approximated by any[].
	Trailing []Type
	// Variadic are the elements as written while a spread among them still
	// depends on a type parameter ([...T, string]). The other fields are then
	// what is known of the tuple; substituting recomputes it from these.
	Variadic []TupleElement
}

func (tt *TupleType) String() string {
	if tt.Variadic != nil {
		parts := make([]string, len(tt.Variadic))
		for i, e := range tt.Variadic {
			parts[i] = e.Type.String()
			if e.Spread {
				parts[i] = "..." + parts[i]
			} else if e.Optional {
				parts[i] += "?"
			}
		}
		return "[" + strings.Join(parts, ", ") + "]"
	}
	var elements strings.Builder
	elements.WriteString("[")

	numElements := len(tt.ElementTypes)
	for i, elemType := range tt.ElementTypes {
		if elemType != nil {
			elements.WriteString(elemType.String())
		} else {
			elements.WriteString("<nil>")
		}

		// Add optional marker if this element is optional
		if i < len(tt.OptionalElements) && tt.OptionalElements[i] {
			elements.WriteString("?")
		}

		if i < numElements-1 {
			elements.WriteString(", ")
		}
	}

	// Add rest element if present
	if tt.RestElementType != nil {
		if numElements > 0 {
			elements.WriteString(", ")
		}
		elements.WriteString("...")
		elements.WriteString(tt.RestElementType.String())
	}
	for _, t := range tt.Trailing {
		elements.WriteString(", ")
		elements.WriteString(t.String())
	}

	elements.WriteString("]")
	return elements.String()
}

func (tt *TupleType) typeNode() {}

func (tt *TupleType) Equals(other Type) bool {
	return tt.equalsIn(other, nil)
}

func (tt *TupleType) equalsIn(other Type, s *equalsState) bool {
	otherTt, ok := other.(*TupleType)
	if !ok {
		return false // Not a TupleType
	}
	if tt == nil || otherTt == nil {
		return tt == otherTt // Both must be nil or non-nil
	}

	// Check element types
	if len(tt.ElementTypes) != len(otherTt.ElementTypes) {
		return false // Different number of elements
	}
	if len(tt.OptionalElements) != len(otherTt.OptionalElements) {
		return false // Different optional element tracking
	}

	// Check element types (invariant check for simplicity)
	for i, elem1 := range tt.ElementTypes {
		elem2 := otherTt.ElementTypes[i]
		if (elem1 == nil) != (elem2 == nil) {
			return false // One nil, one not
		}
		if elem1 != nil && !equalsIn(elem1, elem2, s) {
			return false // Element types differ
		}
	}

	// Check optional element markers
	for i, opt1 := range tt.OptionalElements {
		if opt1 != otherTt.OptionalElements[i] {
			return false // Optional element markers differ
		}
	}

	// Check rest element type
	if (tt.RestElementType == nil) != (otherTt.RestElementType == nil) {
		return false // One has rest element, other doesn't
	}
	if tt.RestElementType != nil && !equalsIn(tt.RestElementType, otherTt.RestElementType, s) {
		return false // Rest element types differ
	}
	if len(tt.Variadic) != len(otherTt.Variadic) {
		return false
	}
	for i, e := range tt.Variadic {
		o := otherTt.Variadic[i]
		if e.Spread != o.Spread || e.Optional != o.Optional || !equalsIn(e.Type, o.Type, s) {
			return false
		}
	}
	if len(tt.Trailing) != len(otherTt.Trailing) {
		return false
	}
	for i, t := range tt.Trailing {
		if !equalsIn(t, otherTt.Trailing[i], s) {
			return false
		}
	}

	return true // All checks passed
}
