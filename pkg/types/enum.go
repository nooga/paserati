package types

import (
	"fmt"
	"sort"
	"strings"
)

// EnumType represents an enum type (e.g., Color with members Red, Green, Blue)
type EnumType struct {
	Name      string
	Members   map[string]*EnumMemberType // Map of member name to member type
	IsConst   bool                       // True for const enums
	IsNumeric bool                       // True if all members are numeric

	// MemberOrder lists the member names in declaration order, which is the
	// order TypeScript prints and unions them in. Members itself is a map.
	MemberOrder []string
}

// OrderedMemberNames returns the member names in declaration order, falling
// back to alphabetical order for enums built without recording one.
func (e *EnumType) OrderedMemberNames() []string {
	if len(e.MemberOrder) == len(e.Members) {
		return e.MemberOrder
	}
	names := make([]string, 0, len(e.Members))
	for name := range e.Members {
		names = append(names, name)
	}
	sort.Strings(names)
	return names
}

// EnumMemberType represents a specific enum member literal type (e.g., Color.Red)
type EnumMemberType struct {
	EnumName   string      // Parent enum name
	MemberName string      // Member name
	Value      interface{} // Runtime value (int, float64 or string)
	Parent     *EnumType   // The enum this member belongs to (nil if unknown)
	// Fresh marks the type of an expression that names the member, which
	// widens to the enum where a literal's does (`{ mode: Mode.Idle }` has a
	// Mode); the member as a written type does not. Not part of its identity.
	Fresh bool
	fresh *EnumMemberType
}

// NewEnumMemberType returns the type of a member of parent.
func NewEnumMemberType(parent *EnumType, name string, value interface{}) *EnumMemberType {
	em := &EnumMemberType{EnumName: parent.Name, MemberName: name, Value: value, Parent: parent}
	fresh := *em
	fresh.Fresh = true
	em.fresh = &fresh
	return em
}

// AsFresh is em as the type of an expression that names it.
func (em *EnumMemberType) AsFresh() *EnumMemberType {
	if em.fresh != nil {
		return em.fresh
	}
	return em
}

// AsDeclared is em as a written type.
func (em *EnumMemberType) AsDeclared() *EnumMemberType {
	if em.Fresh && em.Parent != nil && em.Parent.Members[em.MemberName] != nil {
		return em.Parent.Members[em.MemberName]
	}
	return em
}

// widened is the enum of a fresh member, else em.
func (em *EnumMemberType) widened() Type {
	if em.Fresh && em.Parent != nil {
		return em.Parent.UnionOfMembers()
	}
	return em
}

// UnionOfMembers returns the enum as a type: the union of all its members.
func (e *EnumType) UnionOfMembers() Type {
	members := make([]Type, 0, len(e.Members))
	names := make([]string, 0, len(e.Members))
	for name := range e.Members {
		names = append(names, name)
	}
	sort.Strings(names)
	for _, name := range names {
		members = append(members, e.Members[name])
	}
	return &UnionType{Types: members}
}

// String returns the string representation of the enum type
func (e *EnumType) String() string {
	// The enum object, as tsc prints it.
	return fmt.Sprintf("typeof %s", e.Name)
}

// TypeString returns the type string representation
func (e *EnumType) TypeString() string {
	// For type contexts, enum type is the union of all its members
	var memberTypes []string
	for _, memberName := range e.OrderedMemberNames() {
		memberTypes = append(memberTypes, e.Members[memberName].String())
	}
	return strings.Join(memberTypes, " | ")
}

// GetName returns the enum name
func (e *EnumType) GetName() string {
	return e.Name
}

// String returns the string representation of the enum member type
func (em *EnumMemberType) String() string {
	// The member of a single-member enum is the enum type itself, which
	// tsc prints by the enum's name.
	if em.Parent != nil && len(em.Parent.Members) == 1 {
		return em.EnumName
	}
	return fmt.Sprintf("%s.%s", em.EnumName, em.MemberName)
}

// TypeString returns the type string representation
func (em *EnumMemberType) TypeString() string {
	return em.String()
}

// GetName returns the member name (for consistency with other types)
func (em *EnumMemberType) GetName() string {
	return em.MemberName
}

// IsEnumType checks if a type is an EnumType
func IsEnumType(t Type) bool {
	_, ok := t.(*EnumType)
	return ok
}

// IsEnumMemberType checks if a type is an EnumMemberType
func IsEnumMemberType(t Type) bool {
	_, ok := t.(*EnumMemberType)
	return ok
}

// IsNumericEnumLikeType checks if a type is a numeric enum or numeric enum member.
// This is used for arithmetic operator type checking - enums with numeric members
// are treated as compatible with 'number' for operators like +, -, *, /, %, **.
func IsNumericEnumLikeType(t Type) bool {
	if em, ok := t.(*EnumMemberType); ok {
		switch em.Value.(type) {
		case int, float64:
			return true
		}
		return false
	}
	if et, ok := t.(*EnumType); ok {
		return et.IsNumeric
	}
	// Also check union types that are all numeric enum members
	if u, ok := t.(*UnionType); ok {
		for _, m := range u.Types {
			if !IsNumericEnumLikeType(m) {
				return false
			}
		}
		return len(u.Types) > 0
	}
	return false
}

// GetEnumMemberValue returns the value of an enum member if it's an enum member type
func GetEnumMemberValue(t Type) (interface{}, bool) {
	if em, ok := t.(*EnumMemberType); ok {
		return em.Value, true
	}
	return nil, false
}

// typeNode implements the Type interface marker method
func (e *EnumType) typeNode() {}

// Equals checks if this enum type equals another type
func (e *EnumType) Equals(other Type) bool {
	if other == nil {
		return false
	}
	o, ok := other.(*EnumType)
	if !ok {
		return false
	}
	return e.Name == o.Name && e.IsConst == o.IsConst
}

// typeNode implements the Type interface marker method
func (em *EnumMemberType) typeNode() {}

// Equals checks if this enum member type equals another type
func (em *EnumMemberType) Equals(other Type) bool {
	if other == nil {
		return false
	}
	o, ok := other.(*EnumMemberType)
	if !ok {
		return false
	}
	return em.EnumName == o.EnumName && em.MemberName == o.MemberName
}

// AsObject is the object the declaration of e makes, as an object type: of its
// members and, if it is numeric, the names it has for their values.
func (e *EnumType) AsObject() *ObjectType {
	obj := NewObjectType()
	for _, name := range e.OrderedMemberNames() {
		obj.WithProperty(name, e.UnionOfMembers())
	}
	if e.IsNumeric {
		obj.IndexSignatures = []*IndexSignature{{KeyType: Number, ValueType: String}}
	}
	return obj
}
