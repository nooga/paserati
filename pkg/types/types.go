package types

import (
	"fmt"
	"strings"
)

// Type is the interface implemented by all type representations.
type Type interface {
	// String returns a string representation of the type, suitable for debugging or printing.
	String() string
	// Equals checks if this type is structurally equivalent to another type.
	Equals(other Type) bool
	// TODO: Add IsAssignableTo(target Type) bool

	// typeNode() is a marker method to ensure only types defined in this package
	// can be assigned to the Type interface. This prevents accidental implementation
	// elsewhere and makes the type system closed for now.
	typeNode()
}

// ForwardReferenceType represents a forward reference to a generic class being defined
type ForwardReferenceType struct {
	ClassName      string
	TypeParameters []*TypeParameter
}

// TypeAliasForwardReference represents a forward reference to a type alias being defined
type TypeAliasForwardReference struct {
	AliasName string
	// Resolve, when set, gives the alias's type where the reference was
	// written (a recursive alias's reference to itself), for relating two
	// references to different aliases structurally.
	Resolve func() Type
}

// GenericTypeAliasForwardReference represents a forward reference to a generic type alias being defined
type GenericTypeAliasForwardReference struct {
	AliasName     string
	TypeArguments []Type
	// Scope looks a type name up where the reference was written. A
	// reference can be resolved far from there: zod's ZodType declares
	// `optional(): ZodOptional<this>` before ZodOptional, and the reference
	// is resolved in the module calling optional(), where ZodOptional is
	// not in scope.
	Scope func(name string) (Type, bool)
}

// ParameterizedForwardReferenceType represents a forward reference to a generic class with type arguments
// For example, Node<T> when used inside the Node<T> class definition
type ParameterizedForwardReferenceType struct {
	ClassName     string
	TypeArguments []Type
	// Scope looks a value name up where the reference was written, for
	// resolving it in a module that does not have the class in scope
	// (`e("a").not` where E's getter returns E<T>, from another module).
	Scope func(name string) (Type, bool)
}

func (frt *ForwardReferenceType) String() string {
	return frt.ClassName
}

func (frt *ForwardReferenceType) Equals(other Type) bool {
	if otherFrt, ok := other.(*ForwardReferenceType); ok {
		return frt.ClassName == otherFrt.ClassName
	}
	return false
}

func (frt *ForwardReferenceType) typeNode() {}

// ObjectTypeMarker is used in type narrowing to indicate "typeof x === 'object'" constraints
// This filters union types to only object-like types (objects, arrays, but not primitives)
type ObjectTypeMarker struct{}

func (o *ObjectTypeMarker) String() string { return "object-types" }
func (o *ObjectTypeMarker) Equals(other Type) bool {
	_, ok := other.(*ObjectTypeMarker)
	return ok
}
func (o *ObjectTypeMarker) typeNode() {}

// PropertyExistenceMarker is used in type narrowing for "prop in obj" checks
// This filters union types to only types that have the specified property
type PropertyExistenceMarker struct {
	PropertyName string
}

func (p *PropertyExistenceMarker) String() string {
	return fmt.Sprintf("has-property-%s", p.PropertyName)
}
func (p *PropertyExistenceMarker) Equals(other Type) bool {
	if o, ok := other.(*PropertyExistenceMarker); ok {
		return p.PropertyName == o.PropertyName
	}
	return false
}
func (p *PropertyExistenceMarker) typeNode() {}

// standsFor is the aliased type, or nil before the alias has one.
func (tafr *TypeAliasForwardReference) standsFor() Type {
	if tafr.Resolve == nil {
		return nil
	}
	t := tafr.Resolve()
	if _, still := t.(*TypeAliasForwardReference); still {
		return nil
	}
	return t
}

func (tafr *TypeAliasForwardReference) String() string {
	return tafr.AliasName
}

func (tafr *TypeAliasForwardReference) Equals(other Type) bool {
	if otherTafr, ok := other.(*TypeAliasForwardReference); ok {
		return tafr.AliasName == otherTafr.AliasName
	}
	return false
}

func (tafr *TypeAliasForwardReference) typeNode() {}

func (gtafr *GenericTypeAliasForwardReference) String() string {
	return gtafr.AliasName + "<...>"
}

func (gtafr *GenericTypeAliasForwardReference) Equals(other Type) bool {
	return gtafr.equalsIn(other, nil)
}

func (gtafr *GenericTypeAliasForwardReference) equalsIn(other Type, s *equalsState) bool {
	o, ok := other.(*GenericTypeAliasForwardReference)
	if !ok || gtafr.AliasName != o.AliasName || len(gtafr.TypeArguments) != len(o.TypeArguments) {
		return false
	}
	for i, a := range gtafr.TypeArguments {
		if b := o.TypeArguments[i]; a != b && (a == nil || b == nil || !equalsIn(a, b, s)) {
			return false
		}
	}
	return true
}

func (gtafr *GenericTypeAliasForwardReference) typeNode() {}

func (pfrt *ParameterizedForwardReferenceType) String() string {
	if len(pfrt.TypeArguments) == 0 {
		return pfrt.ClassName
	}

	var argStrs []string
	for _, arg := range pfrt.TypeArguments {
		if arg != nil {
			argStrs = append(argStrs, arg.String())
		} else {
			argStrs = append(argStrs, "unknown")
		}
	}
	return fmt.Sprintf("%s<%s>", pfrt.ClassName, strings.Join(argStrs, ", "))
}

func (pfrt *ParameterizedForwardReferenceType) Equals(other Type) bool {
	if otherPfrt, ok := other.(*ParameterizedForwardReferenceType); ok {
		if pfrt.ClassName != otherPfrt.ClassName {
			return false
		}
		if len(pfrt.TypeArguments) != len(otherPfrt.TypeArguments) {
			return false
		}
		for i, arg := range pfrt.TypeArguments {
			if !arg.Equals(otherPfrt.TypeArguments[i]) {
				return false
			}
		}
		return true
	}
	return false
}

func (pfrt *ParameterizedForwardReferenceType) typeNode() {}

// MappedType represents a mapped type like { [P in K]: T }
// This is used for utility types like Partial<T>, Readonly<T>, etc.
type MappedType struct {
	TypeParameter  string // The iteration variable (e.g., "P" in [P in K])
	ConstraintType Type   // The type being iterated over (e.g., K in [P in K])
	ValueType      Type   // The resulting value type for each property

	// NameType renames or drops keys (N in [P in K as N]); nil without `as`.
	NameType Type

	// Modifiers for the mapped type
	ReadonlyModifier string // "+", "-", or "" (for readonly modifier)
	OptionalModifier string // "+", "-", or "" (for optional modifier)

	// ModifiersType is the object whose `?` and readonly the mapping copies
	// when its keys are a type parameter constrained to `keyof X` rather
	// than `keyof X` itself (Pick<T, K extends keyof T>): tsc's
	// getModifiersTypeFromMappedType. Nil when the mapping has none.
	ModifiersType Type

	// Alias is the type alias this mapped type was made by.
	Alias *AliasRef

	// Distribute, when set, gives the mapped type over a type alias that was
	// not resolved when this one was made, nil until it is: a union's members
	// are mapped one by one and a primitive is left as it is.
	Distribute func() Type
}

func (mt *MappedType) String() string {
	if mt.Alias != nil {
		return mt.Alias.String()
	}
	var modifiers []string
	if mt.ReadonlyModifier == "+" {
		modifiers = append(modifiers, "readonly")
	} else if mt.ReadonlyModifier == "-" {
		modifiers = append(modifiers, "-readonly")
	}

	optionalMark := ""
	if mt.OptionalModifier == "+" {
		optionalMark = "?"
	} else if mt.OptionalModifier == "-" {
		optionalMark = "-?"
	}

	modifierStr := ""
	if len(modifiers) > 0 {
		modifierStr = strings.Join(modifiers, " ") + " "
	}

	constraintStr := "unknown"
	if mt.ConstraintType != nil {
		constraintStr = mt.ConstraintType.String()
	}

	valueStr := "unknown"
	if mt.ValueType != nil {
		valueStr = mt.ValueType.String()
	}

	if mt.NameType != nil {
		constraintStr += " as " + mt.NameType.String()
	}
	return fmt.Sprintf("{ %s[%s in %s]%s: %s }", modifierStr, mt.TypeParameter, constraintStr, optionalMark, valueStr)
}

func (mt *MappedType) Equals(other Type) bool { return mt.equalsIn(other, nil) }

func (mt *MappedType) equalsIn(other Type, s *equalsState) bool {
	otherMt, ok := other.(*MappedType)
	if !ok {
		return false
	}

	if mt.TypeParameter != otherMt.TypeParameter {
		return false
	}

	if mt.ReadonlyModifier != otherMt.ReadonlyModifier {
		return false
	}

	if mt.OptionalModifier != otherMt.OptionalModifier {
		return false
	}

	if !equalsIn(mt.ConstraintType, otherMt.ConstraintType, s) {
		return false
	}

	if (mt.NameType == nil) != (otherMt.NameType == nil) || mt.NameType != nil && !equalsIn(mt.NameType, otherMt.NameType, s) {
		return false
	}

	return equalsIn(mt.ValueType, otherMt.ValueType, s)
}

func (mt *MappedType) typeNode() {}

// KeyofType represents a keyof type operator like keyof T
// This evaluates to a union of string literal types representing the keys of the operand type
type KeyofType struct {
	OperandType Type // The type we're getting keys from
}

func (kt *KeyofType) String() string {
	operandStr := "unknown"
	if kt.OperandType != nil {
		operandStr = kt.OperandType.String()
		switch kt.OperandType.(type) {
		case *UnionType, *IntersectionType, *ConditionalType:
			// keyof binds tighter than | and &.
			operandStr = "(" + operandStr + ")"
		}
	}
	return fmt.Sprintf("keyof %s", operandStr)
}

func (kt *KeyofType) Equals(other Type) bool { return kt.equalsIn(other, nil) }

func (kt *KeyofType) equalsIn(other Type, s *equalsState) bool {
	otherKt, ok := other.(*KeyofType)
	if !ok {
		return false
	}
	return equalsIn(kt.OperandType, otherKt.OperandType, s)
}

func (kt *KeyofType) typeNode() {}

// TypeofType represents a typeof type operator like typeof someVariable
// This extracts the type of a value from the type environment
type TypeofType struct {
	Identifier string   // The identifier whose type we're extracting
	Path       []string // Full dotted path (`typeof a.b.c`), when longer than the identifier
	// Scope is the checker scope the query was written in, when it was left
	// for later: it names the identifier there, also once the type reaches
	// another module through an export.
	Scope any
}

func (tt *TypeofType) String() string {
	if len(tt.Path) > 1 {
		return "typeof " + strings.Join(tt.Path, ".")
	}
	return fmt.Sprintf("typeof %s", tt.Identifier)
}

func (tt *TypeofType) Equals(other Type) bool {
	otherTt, ok := other.(*TypeofType)
	if !ok {
		return false
	}
	return tt.Identifier == otherTt.Identifier && strings.Join(tt.Path, ".") == strings.Join(otherTt.Path, ".")
}

func (tt *TypeofType) typeNode() {}

// InferType represents an infer type in conditional types like infer R
// This is used to capture and infer types during conditional type resolution
type InferType struct {
	TypeParameter string // The type parameter being inferred (e.g., 'R' in 'infer R')
	// Constraint is the constraint implied by where it is written: `infer X`
	// as the argument for a constrained type parameter (EF<infer X> of
	// `EF<T extends S>` makes X extend S), or nil.
	Constraint Type
	// Extends is the written constraint, `infer X extends C`: a candidate C
	// does not admit fails the match.
	Extends Type
	// Outer marks a mention, in the clauses of a conditional nested in the
	// true branch, of what the outer conditional infers: in
	// `T extends (infer P)[] ? unknown extends P ? A : B : C` the second P is
	// not a place to infer to, but a type still to come.
	Outer bool
}

func (it *InferType) String() string {
	if it.Outer {
		return it.TypeParameter
	}
	return fmt.Sprintf("infer %s", it.TypeParameter)
}

func (it *InferType) Equals(other Type) bool {
	otherIt, ok := other.(*InferType)
	if !ok {
		return false
	}
	return it.TypeParameter == otherIt.TypeParameter
}

func (it *InferType) typeNode() {}

// TypePredicateType represents a type predicate like 'x is string'
// This is used in function return types to indicate type guards
type TypePredicateType struct {
	ParameterName string // The parameter being tested (e.g., "x" in "x is string")
	Type          Type   // The type being tested for
	// Asserts marks an assertion signature (`asserts x is T`, or bare
	// `asserts x`, whose Type is unknown): it narrows after the call returns.
	Asserts bool
}

func (tpt *TypePredicateType) String() string {
	typeStr := "unknown"
	if tpt.Type != nil {
		typeStr = tpt.Type.String()
	}
	if tpt.Asserts {
		if tpt.Type == Unknown {
			return "asserts " + tpt.ParameterName
		}
		return fmt.Sprintf("asserts %s is %s", tpt.ParameterName, typeStr)
	}
	return fmt.Sprintf("%s is %s", tpt.ParameterName, typeStr)
}

func (tpt *TypePredicateType) Equals(other Type) bool {
	otherTpt, ok := other.(*TypePredicateType)
	if !ok {
		return false
	}
	if tpt.ParameterName != otherTpt.ParameterName {
		return false
	}
	return tpt.Type.Equals(otherTpt.Type)
}

func (tpt *TypePredicateType) typeNode() {}

// IndexedAccessType represents an indexed access type like T[K]
// This is used to access properties of a type using a key type
type IndexedAccessType struct {
	ObjectType Type // The type we're indexing into (e.g., T in T[K])
	IndexType  Type // The key type used for indexing (e.g., K in T[K])
}

func (iat *IndexedAccessType) String() string {
	objectStr := "unknown"
	if iat.ObjectType != nil {
		objectStr = iat.ObjectType.String()
		switch iat.ObjectType.(type) {
		case *UnionType, *IntersectionType, *ConditionalType, *KeyofType:
			// The indexed type is a postfix operand: (A | B)[K].
			objectStr = "(" + objectStr + ")"
		}
	}
	indexStr := "unknown"
	if iat.IndexType != nil {
		indexStr = iat.IndexType.String()
	}
	return fmt.Sprintf("%s[%s]", objectStr, indexStr)
}

func (iat *IndexedAccessType) Equals(other Type) bool { return iat.equalsIn(other, nil) }

func (iat *IndexedAccessType) equalsIn(other Type, s *equalsState) bool {
	otherIat, ok := other.(*IndexedAccessType)
	if !ok {
		return false
	}
	return equalsIn(iat.ObjectType, otherIat.ObjectType, s) && equalsIn(iat.IndexType, otherIat.IndexType, s)
}

func (iat *IndexedAccessType) typeNode() {}

// ConditionalType represents a conditional type: CheckType extends ExtendsType ? TrueType : FalseType
type ConditionalType struct {
	CheckType   Type // The type being checked (T in T extends U ? X : Y)
	ExtendsType Type // The type being extended/checked against (U in T extends U ? X : Y)
	TrueType    Type // The type when condition is true (X in T extends U ? X : Y)
	FalseType   Type // The type when condition is false (Y in T extends U ? X : Y)

	// Alias is the type alias this conditional type was made by.
	Alias *AliasRef

	// Distributed tells how to instantiate the type again once its check type
	// is known, when it may distribute over a union then.
	Distributed *Distribution
}

func (ct *ConditionalType) String() string {
	if ct.Alias != nil {
		return ct.Alias.String()
	}
	checkStr := "unknown"
	if ct.CheckType != nil {
		checkStr = ct.CheckType.String()
	}
	extendsStr := "unknown"
	if ct.ExtendsType != nil {
		extendsStr = ct.ExtendsType.String()
	}
	trueStr := "unknown"
	if ct.TrueType != nil {
		trueStr = ct.TrueType.String()
	}
	falseStr := "unknown"
	if ct.FalseType != nil {
		falseStr = ct.FalseType.String()
	}
	return fmt.Sprintf("%s extends %s ? %s : %s", checkStr, extendsStr, trueStr, falseStr)
}

func (ct *ConditionalType) Equals(other Type) bool { return ct.equalsIn(other, nil) }

func (ct *ConditionalType) equalsIn(other Type, s *equalsState) bool {
	otherCt, ok := other.(*ConditionalType)
	if !ok {
		return false
	}
	return equalsIn(ct.CheckType, otherCt.CheckType, s) &&
		equalsIn(ct.ExtendsType, otherCt.ExtendsType, s) &&
		equalsIn(ct.TrueType, otherCt.TrueType, s) &&
		equalsIn(ct.FalseType, otherCt.FalseType, s)
}

func (ct *ConditionalType) typeNode() {}

// TemplateLiteralType represents a template literal type like `Hello ${T}!`
// This is used for string manipulation at the type level
type TemplateLiteralType struct {
	Parts []TemplateLiteralPart // Alternating string and type parts
}

// TemplateLiteralPart represents a part of a template literal type
type TemplateLiteralPart struct {
	IsLiteral bool   // true for string literals, false for type interpolations
	Literal   string // string content (when IsLiteral=true)
	Type      Type   // interpolated type (when IsLiteral=false)
}

func (tlt *TemplateLiteralType) String() string {
	var out strings.Builder
	out.WriteString("`")
	for _, part := range tlt.Parts {
		if part.IsLiteral {
			// Escape backticks and dollar signs in string parts
			escaped := strings.ReplaceAll(part.Literal, "`", "\\`")
			escaped = strings.ReplaceAll(escaped, "$", "\\$")
			out.WriteString(escaped)
		} else {
			out.WriteString("${")
			if part.Type != nil {
				out.WriteString(part.Type.String())
			} else {
				out.WriteString("unknown")
			}
			out.WriteString("}")
		}
	}
	out.WriteString("`")
	return out.String()
}

func (tlt *TemplateLiteralType) Equals(other Type) bool {
	otherTlt, ok := other.(*TemplateLiteralType)
	if !ok {
		return false
	}
	if len(tlt.Parts) != len(otherTlt.Parts) {
		return false
	}
	for i, part := range tlt.Parts {
		otherPart := otherTlt.Parts[i]
		if part.IsLiteral != otherPart.IsLiteral {
			return false
		}
		if part.IsLiteral {
			if part.Literal != otherPart.Literal {
				return false
			}
		} else {
			if (part.Type == nil) != (otherPart.Type == nil) {
				return false
			}
			if part.Type != nil && !part.Type.Equals(otherPart.Type) {
				return false
			}
		}
	}
	return true
}

func (tlt *TemplateLiteralType) typeNode() {}
