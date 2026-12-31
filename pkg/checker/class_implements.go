package checker

import (
	"fmt"
	"strings"

	"github.com/nooga/paserati/pkg/errors"
	"github.com/nooga/paserati/pkg/parser"
	"github.com/nooga/paserati/pkg/types"
)

// checkImplementsClause checks a class against one type it implements, which
// may be an interface, a class, or an alias of object types. An implemented
// type is no base type: the class does not get its members but has to declare
// them.
func (c *Checker) checkImplementsClause(body *parser.ClassBody, instanceType *types.ObjectType, clause parser.Expression, errNode parser.Node) {
	implemented := c.resolveTypeAnnotation(clause)
	if implemented == nil {
		return
	}
	if obj, ok := c.resolveExtendedInterfaceObjectType(implemented); ok && obj != nil {
		c.checkImplementation(body, instanceType, obj, implementedName(clause), errNode)
		return
	}
	switch types.GetEffectiveType(implemented).(type) {
	case *types.UnionType, *types.TypeParameterType, *types.LiteralType:
		c.addErrorAtStart(clause, errors.TS2422, "A class can only implement an object type or intersection of object types with statically known members.")
	}
}

// implementedName is the type an implements clause names, as tsc prints it.
func implementedName(clause parser.Expression) string {
	switch t := clause.(type) {
	case *parser.MemberExpression:
		return t.Property.String()
	case *parser.GenericTypeRef:
		if t.Qualifier != nil {
			unqualified := *t
			unqualified.Qualifier = nil
			return unqualified.String()
		}
	}
	return clause.String()
}

// checkImplementation checks that a class has what the type it implements
// requires. Like tsc's issueMemberSpecificError, a failure is reported on each
// member of the class that does not fit (TS2416), and on the class (TS2420, or
// TS2720 for an implemented class) only when no member explains it.
func (c *Checker) checkImplementation(body *parser.ClassBody, classType, implemented *types.ObjectType, name string, errNode parser.Node) {
	// `this` is a type parameter on both sides, as in checkInterfaceExtends:
	// `next(): Impl` does not implement `next(): this`.
	this := &types.TypeParameterType{Parameter: &types.TypeParameter{Name: "this", Constraint: classType}}
	isClass := implemented.IsClassInstance()
	if seen, ok := c.withThisArgument(implemented, this).(*types.ObjectType); ok {
		implemented = seen
	}
	compatible := func(own, required types.Type) bool {
		return c.isCompatibleWithInterfaceProperty(c.bindReceiver(own, this), c.bindReceiver(required, this))
	}
	className := classType.GetClassName()
	if classType.ClassMeta != nil {
		className = classType.ClassMeta.DisplayName()
	}
	detail := c.missingFromImplementation(classType, implemented, className, name, compatible)
	if detail == "" {
		return
	}
	if members, _ := c.reportMembersNotAssignable(className, name, body, classType, implemented, compatible); members {
		return
	}
	code, head := errors.TS2420, fmt.Sprintf("Class '%s' incorrectly implements interface '%s'.", className, name)
	if isClass {
		code, head = errors.TS2720, fmt.Sprintf("Class '%s' incorrectly implements class '%s'. Did you mean to extend '%s' and inherit its members as a subclass?", className, name, name)
	}
	c.addErrorWithCode(errNode, code, head+"\n  "+detail)
}

// missingFromImplementation says what classType lacks of the type it
// implements, or "" when it has it all.
func (c *Checker) missingFromImplementation(classType, implemented *types.ObjectType, className, name string, compatible func(own, required types.Type) bool) string {
	// The class's own members and its superclasses'.
	own := make(map[string]types.Type, len(classType.Props()))
	for _, base := range classType.Bases() {
		if baseObj, ok := c.resolveStructural(base).(*types.ObjectType); ok && baseObj.IsClassInstance() {
			for name, t := range baseObj.GetEffectiveProperties() {
				own[name] = t
			}
		}
	}
	for name, t := range classType.Props() {
		own[name] = t
	}
	required := implemented.GetEffectiveProperties()
	for _, prop := range types.SortedPropertyNames(required) {
		t, has := own[prop]
		if !has && !implemented.IsPropertyOptional(prop) {
			t = c.rel.ObjectMember(prop)
			has = t != nil
		}
		if !has {
			if implemented.IsPropertyOptional(prop) {
				continue
			}
			return fmt.Sprintf("Property '%s' is missing in type '%s' but required in type '%s'.", memberDisplayName(prop), className, name)
		}
		if !compatible(t, required[prop]) {
			return fmt.Sprintf("Types of property '%s' are incompatible.", prop)
		}
	}
	// A class's instances have call signatures only from an interface merged
	// with it.
	if sigs := implemented.CallSigs(); len(sigs) > 0 && len(classType.CallSigs()) == 0 {
		return fmt.Sprintf("Type '%s' provides no match for the signature '%s'.", className, sigs[0].String())
	}
	if sigs := implemented.ConstructSigs(); len(sigs) > 0 && len(classType.ConstructSigs()) == 0 {
		return fmt.Sprintf("Type '%s' provides no match for the signature 'new %s'.", className, sigs[0].String())
	}
	// Nor is an index signature implied by a class's members.
	for _, sig := range implemented.IndexSigs() {
		if sig != nil && !sig.Synthetic && !sig.Permissive && sig.ValueType != nil && !c.hasIndexFor(classType, sig) {
			return fmt.Sprintf("Index signature for type '%s' is missing in type '%s'.", sig.KeyType, className)
		}
	}
	return ""
}

// hasIndexFor reports whether classType, or a class it extends, has an index
// signature that covers the key type of sig with an assignable value.
func (c *Checker) hasIndexFor(classType *types.ObjectType, sig *types.IndexSignature) bool {
	for obj, depth := classType, 0; obj != nil && depth < 32; depth++ {
		for _, own := range obj.IndexSigs() {
			if own == nil || own.Synthetic || own.ValueType == nil {
				continue
			}
			if own.KeyType == sig.KeyType || own.KeyType == types.String && sig.KeyType == types.Number {
				return c.isAssignableWithExpansion(own.ValueType, sig.ValueType)
			}
		}
		if len(obj.Bases()) == 0 {
			return false
		}
		if obj, _ = c.resolveStructural(obj.Bases()[0]).(*types.ObjectType); obj == nil {
			return true // a base of an unknown shape
		}
	}
	return true
}

// memberDisplayName is a member's name as it is written: a well-known symbol's
// member has a name of its own here.
func memberDisplayName(name string) string {
	if name == "__COMPUTED_PROPERTY__" {
		return "[Symbol.iterator]"
	}
	if symbol, ok := strings.CutPrefix(name, "@@symbol:"); ok {
		return "[Symbol." + symbol + "]"
	}
	return name
}
