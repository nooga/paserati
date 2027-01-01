package types

import (
	"strconv"

	"github.com/nooga/paserati/pkg/vm"
)

// --- Primitive Types ---

// Primitive represents a fundamental, non-composite type.
type Primitive struct {
	Name string
}

func (p *Primitive) String() string {
	return p.Name
}
func (p *Primitive) typeNode() {}
func (p *Primitive) Equals(other Type) bool {
	// Primitives are singletons, so pointer equality is sufficient.
	return p == other
}

// Pre-defined instances for common primitive types
var (
	Number    = &Primitive{Name: "number"}
	String    = &Primitive{Name: "string"}
	Boolean   = &Primitive{Name: "boolean"}
	Symbol    = &Primitive{Name: "symbol"}
	BigInt    = &Primitive{Name: "bigint"}
	Null      = &Primitive{Name: "null"}
	Undefined = &Primitive{Name: "undefined"}
	Any       = &Primitive{Name: "any"}
	Unknown   = &Primitive{Name: "unknown"}
	Never     = &Primitive{Name: "never"}
	Void      = &Primitive{Name: "void"}
	RegExp    = &Primitive{Name: "RegExp"}
	// NonPrimitive is the type of the `object` keyword — excludes primitive types.
	// Distinct from `{}` (empty ObjectType) which accepts all non-null values.
	NonPrimitive = &Primitive{Name: "object"}
)

// TypeofResultType represents the union of all possible string literals that the typeof operator can return
var TypeofResultType = NewUnionType(
	&LiteralType{Value: vm.String("undefined")},
	&LiteralType{Value: vm.String("boolean")},
	&LiteralType{Value: vm.String("number")},
	&LiteralType{Value: vm.String("bigint")},
	&LiteralType{Value: vm.String("string")},
	&LiteralType{Value: vm.String("function")},
	&LiteralType{Value: vm.String("object")},
	&LiteralType{Value: vm.String("symbol")},
)

// --- Literal Types ---

// LiteralType represents a specific literal value used as a type.
type LiteralType struct {
	Value vm.Value // Holds the literal value (e.g., vm.Number(5), vm.String("hello"))
	// Regular marks the type of an object literal's property that does not
	// widen (`{ kind: "a" as const }`). It is not part of the type's identity.
	Regular bool
	// Fresh marks the type of a literal expression, or one inferred from it:
	// it widens wherever it initializes something mutable (tsc's fresh
	// literal types). It is not part of the type's identity either.
	Fresh bool
}

func (lt *LiteralType) isType()      {}
func (lt *LiteralType) Name() string { return lt.Value.ToString() }
func (lt *LiteralType) String() string {
	// String literal types print quoted, as tsc does: "huge", not huge.
	if lt.Value.Type() == vm.TypeString {
		return strconv.Quote(lt.Value.ToString())
	}
	// Bigint literal types print with their suffix: 1n, -2n.
	if lt.Value.Type() == vm.TypeBigInt {
		return lt.Value.AsBigInt().String() + "n"
	}
	return lt.Value.ToString()
}
func (lt *LiteralType) typeNode() {}
func (lt *LiteralType) Equals(other Type) bool {
	otherLt, ok := other.(*LiteralType)
	if !ok {
		return false // Not a LiteralType
	}
	if lt == nil || otherLt == nil {
		return lt == otherLt // Both must be nil or non-nil
	}

	// Check if underlying vm.Value types are the same
	if lt.Value.Type() != otherLt.Value.Type() {
		return false
	}

	// Compare the actual values based on type
	switch lt.Value.Type() {
	case vm.TypeFloatNumber, vm.TypeIntegerNumber:
		return vm.AsNumber(lt.Value) == vm.AsNumber(otherLt.Value)
	case vm.TypeBigInt:
		return lt.Value.AsBigInt().Cmp(otherLt.Value.AsBigInt()) == 0
	case vm.TypeString:
		return vm.AsString(lt.Value) == vm.AsString(otherLt.Value)
	case vm.TypeBoolean:
		return lt.Value.AsBoolean() == otherLt.Value.AsBoolean()
	case vm.TypeNull, vm.TypeUndefined:
		return true // Already checked type match
	default:
		return false // Should not happen for literal types
	}
}

// IsPrimitive returns true if the type is a primitive type
func IsPrimitive(t Type) bool {
	_, ok := t.(*Primitive)
	return ok
}

// IsNullOrUndefined returns true if the type is null or undefined
func IsNullOrUndefined(t Type) bool {
	return t == Null || t == Undefined
}

// IsLiteral returns true if the type is a literal type
func IsLiteral(t Type) bool {
	_, ok := t.(*LiteralType)
	return ok
}
