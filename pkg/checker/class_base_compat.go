package checker

import (
	"fmt"

	"github.com/nooga/paserati/pkg/errors"
	"github.com/nooga/paserati/pkg/parser"
	"github.com/nooga/paserati/pkg/types"
)

// checkClassMembersAgainstBase reports TS2416 for an instance member whose
// type is not assignable to the member of the same name in the base class
// (checkKindsOfPropertyMemberOverrides / checkTypeAssignableTo on the
// property types). Private members are left alone.
func (c *Checker) checkClassMembersAgainstBase(className string, nameNode *parser.Identifier, body *parser.ClassBody, instanceType *types.ObjectType) {
	if body == nil || instanceType == nil || len(instanceType.Bases()) == 0 {
		return
	}
	baseObj, ok := c.resolveStructural(instanceType.Bases()[0]).(*types.ObjectType)
	if !ok || baseObj.ClassMeta == nil {
		return
	}
	// tsc names the derived class's declared type and the base type as
	// the extends clause instantiates it (`D<T, U>`, `C3<T>`).
	baseName := instanceType.Bases()[0].String()
	if instanceType.ClassMeta != nil {
		className = instanceType.ClassMeta.DisplayName()
	}
	if members, params := c.reportMembersNotAssignable(className, baseName, body, instanceType, baseObj, c.isAssignableWithExpansion); params && !members && nameNode != nil {
		c.addErrorAtStart(nameNode, errors.TS2415, fmt.Sprintf("Class '%s' incorrectly extends base class '%s'.", className, baseName))
	}
}

// reportMembersNotAssignable reports TS2416 for each instance member body
// declares whose type is not assignable to the member of the same name in
// baseObj, and tells whether there was one. params tells whether a parameter
// property is not assignable: tsc reports that on the class, as the property
// is no member of the class's body.
func (c *Checker) reportMembersNotAssignable(className, baseName string, body *parser.ClassBody, instanceType, baseObj *types.ObjectType, assignable func(own, base types.Type) bool) (members, params bool) {
	baseProps := baseObj.GetEffectiveProperties()

	checked := map[string]bool{} // reported: an accessor pair is one member
	check := func(key parser.Expression, isStatic, isPrivate, ownOptional, isParameter bool) {
		if isStatic || isPrivate || key == nil {
			return
		}
		name, text := classMemberName(key)
		if name == "" || checked[name] {
			return
		}
		baseType, exists := baseProps[name]
		if !exists || baseType == nil {
			return
		}
		ownType, ok := instanceType.Props()[name]
		if !ok || ownType == nil {
			return
		}
		ownType = c.resolveTypeofDeep(ownType, 0)
		baseType = c.resolveTypeofDeep(baseType, 0)
		if c.rel.StrictNullChecks && ownOptional && !baseObj.IsPropertyOptional(name) {
			ownType = types.NewUnionType(ownType, types.Undefined)
		}
		if assignable(ownType, baseType) {
			return
		}
		if isParameter {
			params = true
			return
		}
		checked[name] = true
		c.addErrorAtStart(key, errors.TS2416, fmt.Sprintf(
			"Property '%s' in type '%s' is not assignable to the same property in base type '%s'.",
			text, className, baseName))
	}

	for _, prop := range body.Properties {
		check(prop.Key, prop.IsStatic, prop.IsPrivate, prop.Optional, c.parameterProperties[prop] != nil)
	}
	for _, method := range body.Methods {
		if method.Kind == "constructor" {
			continue
		}
		check(method.Key, method.IsStatic, method.IsPrivate, false, false)
	}
	return len(checked) > 0, params
}

// deferredRelationCheck is a relation check postponed until all declarations
// of the program have been resolved.
type deferredRelationCheck struct {
	env *Environment
	run func()
}

// deferRelationCheck registers a check to run once the main passes are done.
func (c *Checker) deferRelationCheck(run func()) {
	if c.skipValidation() {
		return
	}
	c.deferredRelationChecks = append(c.deferredRelationChecks, deferredRelationCheck{env: c.env, run: run})
}

// runDeferredRelationChecks runs and clears the deferred relation checks in
// the environment each was registered in.
func (c *Checker) runDeferredRelationChecks() {
	pending := c.deferredRelationChecks
	c.deferredRelationChecks = nil
	saved := c.env
	for _, check := range pending {
		c.env = check.env
		check.run()
	}
	c.env = saved
}

// resolveTypeofDeep replaces `typeof x` placeholders nested in function
// parameter, return, property, array and union positions by the declared type
// of x. Types without placeholders are returned unchanged.
func (c *Checker) resolveTypeofDeep(t types.Type, depth int) types.Type {
	if t == nil || depth > 6 {
		return t
	}
	switch tt := t.(type) {
	case *types.TypeofType:
		return c.resolveTypeofTypeIfNeeded(tt)
	case *types.ArrayType:
		if el := c.resolveTypeofDeep(tt.ElementType, depth+1); el != tt.ElementType {
			return &types.ArrayType{ElementType: el}
		}
	case *types.UnionType:
		changed := false
		members := make([]types.Type, len(tt.Types))
		for i, m := range tt.Types {
			members[i] = c.resolveTypeofDeep(m, depth+1)
			if members[i] != m {
				changed = true
			}
		}
		if changed {
			return types.NewUnionType(members...)
		}
	case *types.ObjectType:
		changed := false
		props := make(map[string]types.Type, len(tt.Props()))
		for name, pt := range tt.Props() {
			props[name] = c.resolveTypeofDeep(pt, depth+1)
			if props[name] != pt {
				changed = true
			}
		}
		resolveSigs := func(sigs []*types.Signature) []*types.Signature {
			out := make([]*types.Signature, len(sigs))
			for i, sig := range sigs {
				cp := *sig
				cp.ParameterTypes = make([]types.Type, len(sig.ParameterTypes))
				for j, pt := range sig.ParameterTypes {
					cp.ParameterTypes[j] = c.resolveTypeofDeep(pt, depth+1)
					if cp.ParameterTypes[j] != pt {
						changed = true
					}
				}
				cp.ReturnType = c.resolveTypeofDeep(sig.ReturnType, depth+1)
				if cp.ReturnType != sig.ReturnType {
					changed = true
				}
				out[i] = &cp
			}
			return out
		}
		calls := resolveSigs(tt.CallSigs())
		ctors := resolveSigs(tt.ConstructSigs())
		if changed {
			cp := *tt
			cp.Materialize()
			cp.Properties = props
			cp.Materialize()
			cp.CallSignatures = calls
			cp.Materialize()
			cp.ConstructSignatures = ctors
			return &cp
		}
	}
	return t
}

// memberAccessThroughBases returns the access level a class instance type
// gives a member, looking through its base types.
func (c *Checker) memberAccessThroughBases(obj *types.ObjectType, name string, depth int) (types.AccessModifier, bool) {
	if obj == nil || depth > 8 {
		return types.AccessPublic, false
	}
	if obj.ClassMeta != nil {
		if info := obj.ClassMeta.GetMemberAccess(name); info != nil && !info.IsStatic {
			return info.AccessLevel, true
		}
	}
	for _, base := range obj.Bases() {
		if bo, ok := c.resolveStructural(base).(*types.ObjectType); ok {
			if level, found := c.memberAccessThroughBases(bo, name, depth+1); found {
				return level, true
			}
		}
	}
	return types.AccessPublic, false
}

// checkClassHeritageAccessibility reports TS2415 when a derived class makes an
// inherited member less accessible than in its base class (a private member
// shadowing a public or protected one, a protected one shadowing a public
// one) or redeclares a private member of the base.
func (c *Checker) checkClassHeritageAccessibility(node *parser.ClassDeclaration, instanceType *types.ObjectType) {
	if node == nil || node.Name == nil || node.Body == nil || instanceType == nil || len(instanceType.Bases()) == 0 || instanceType.ClassMeta == nil {
		return
	}
	baseObj, ok := c.resolveStructural(instanceType.Bases()[0]).(*types.ObjectType)
	if !ok || baseObj.ClassMeta == nil {
		return
	}
	baseName := baseObj.ClassMeta.ClassName
	if baseName == "" {
		baseName = node.SuperClass.String()
	}
	incompatible := func(name string) bool {
		if len(name) > 0 && name[0] == '#' {
			return false // #private names are scoped to their own class
		}
		own := instanceType.ClassMeta.GetMemberAccess(name)
		if own == nil || own.IsStatic {
			return false
		}
		baseLevel, found := c.memberAccessThroughBases(baseObj, name, 0)
		if !found {
			return false
		}
		switch {
		case baseLevel == types.AccessPrivate:
			return true // separate declarations of a private property
		case baseLevel == types.AccessProtected && own.AccessLevel == types.AccessPrivate:
			return true
		case baseLevel == types.AccessPublic && own.AccessLevel != types.AccessPublic:
			return true
		}
		return false
	}
	report := func() {
		c.addErrorAtStart(node.Name, errors.TS2415, fmt.Sprintf(
			"Class '%s' incorrectly extends base class '%s'.", node.Name.Value, baseName))
	}
	for _, prop := range node.Body.Properties {
		if id, ok := prop.Key.(*parser.Identifier); ok && !prop.IsStatic && incompatible(id.Value) {
			report()
			return
		}
	}
	for _, method := range node.Body.Methods {
		if id, ok := method.Key.(*parser.Identifier); ok && !method.IsStatic && method.Kind != "constructor" && incompatible(id.Value) {
			report()
			return
		}
	}
}

// checkClassStaticHeritageAccessibility is TS2415's static side, TS2417:
// a static member less accessible than the base class static member it
// shadows, or a redeclared private static member.
func (c *Checker) checkClassStaticHeritageAccessibility(node *parser.ClassDeclaration, instanceType *types.ObjectType) {
	if node == nil || node.Name == nil || node.Body == nil || instanceType == nil || len(instanceType.Bases()) == 0 {
		return
	}
	baseObj, ok := c.resolveStructural(instanceType.Bases()[0]).(*types.ObjectType)
	if !ok || baseObj.ClassMeta == nil {
		return
	}
	baseName := baseObj.ClassMeta.ClassName
	if baseName == "" {
		return
	}
	baseIdent, isIdent := node.SuperClass.(*parser.Identifier)
	if !isIdent {
		return
	}
	baseCtorType, _, found := c.env.Resolve(baseIdent.Value)
	if !found {
		return
	}
	baseCtor, isObj := baseCtorType.(*types.ObjectType)
	if !isObj {
		return
	}
	baseStaticLevel := func(name string) (types.AccessModifier, bool) {
		if info := baseCtor.GetMemberAccessInfo(name); info != nil {
			return info.AccessLevel, true
		}
		return types.AccessPublic, false
	}
	incompatible := func(name string, private, protected bool) bool {
		if len(name) > 0 && name[0] == '#' {
			return false
		}
		baseLevel, found := baseStaticLevel(name)
		if !found {
			return false
		}
		switch {
		case baseLevel == types.AccessPrivate:
			return true
		case baseLevel == types.AccessProtected && private:
			return true
		case baseLevel == types.AccessPublic && (private || protected):
			return true
		}
		return false
	}
	report := func() {
		c.addErrorAtStart(node.Name, errors.TS2417, fmt.Sprintf(
			"Class static side 'typeof %s' incorrectly extends base class static side 'typeof %s'.", node.Name.Value, baseName))
	}
	for _, prop := range node.Body.Properties {
		if id, ok := prop.Key.(*parser.Identifier); ok && prop.IsStatic && incompatible(id.Value, prop.IsPrivate, prop.IsProtected) {
			report()
			return
		}
	}
	for _, method := range node.Body.Methods {
		if id, ok := method.Key.(*parser.Identifier); ok && method.IsStatic && incompatible(id.Value, method.IsPrivate, method.IsProtected) {
			report()
			return
		}
	}
}

// checkClassIndexAgainstBase reports TS2415 when an index signature the class
// declares is not assignable to the base class's applicable index signature
// (indexSignaturesRelatedTo within checkTypeAssignableTo of the derived
// instance type to the base type).
func (c *Checker) checkClassIndexAgainstBase(name *parser.Identifier, body *parser.ClassBody, instanceType *types.ObjectType) {
	if name == nil || body == nil || len(body.IndexSignatures) == 0 ||
		instanceType == nil || len(instanceType.Bases()) == 0 {
		return
	}
	baseObj, ok := c.resolveStructural(instanceType.Bases()[0]).(*types.ObjectType)
	if !ok || baseObj.ClassMeta == nil {
		return
	}
	var baseSigs []*types.IndexSignature
	for obj, depth := baseObj, 0; obj != nil && depth < 32; depth++ {
		baseSigs = append(baseSigs, obj.IndexSigs()...)
		if len(obj.Bases()) == 0 {
			break
		}
		obj, _ = c.resolveStructural(obj.Bases()[0]).(*types.ObjectType)
	}
	for _, base := range baseSigs {
		if base.ValueType == nil || (base.KeyType != types.String && base.KeyType != types.Number) {
			continue
		}
		// The class's signature for the key: its own for numbers, else the
		// string one, which applies to numbers as well.
		var own *types.IndexSignature
		for _, sig := range instanceType.IndexSigs() {
			if sig.Synthetic || sig.ValueType == nil {
				continue
			}
			if sig.KeyType == base.KeyType {
				own = sig
				break
			}
			if own == nil && sig.KeyType == types.String {
				own = sig
			}
		}
		if own == nil || own == base ||
			c.isAssignableWithExpansion(c.resolveTypeofDeep(own.ValueType, 0), c.resolveTypeofDeep(base.ValueType, 0)) {
			continue
		}
		className := name.Value
		if instanceType.ClassMeta != nil {
			className = instanceType.ClassMeta.DisplayName()
		}
		keyName := "string"
		if base.KeyType == types.Number {
			keyName = "number"
		}
		c.addErrorAtStart(name, errors.TS2415, fmt.Sprintf(
			"Class '%s' incorrectly extends base class '%s'.\n  '%s' index signatures are incompatible.",
			className, instanceType.Bases()[0].String(), keyName))
		return
	}
}
