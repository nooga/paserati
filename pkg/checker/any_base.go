package checker

import (
	"github.com/nooga/paserati/pkg/parser"
	"github.com/nooga/paserati/pkg/types"
)

// anyBaseIndexSignature is what a class inherits from a base of type `any`
// (`class C extends (await import("m")).B`): every other member exists and is
// any. It is tsc's anyBaseTypeIndexInfo.
var anyBaseIndexSignature = &types.IndexSignature{KeyType: types.String, ValueType: types.Any}

// newAnyBaseInstance is the instance type of a base class of type any.
func newAnyBaseInstance() *types.ObjectType {
	base := types.NewObjectType()
	base.IndexSignatures = []*types.IndexSignature{anyBaseIndexSignature}
	return base
}

// extendAny makes instanceType extend base as a class of type any.
func (c *Checker) extendAny(instanceType *types.ObjectType, base parser.Expression) {
	if instanceType.ClassMeta != nil {
		instanceType.ClassMeta.SetSuperClassWithConstructor(base.String(), types.Any)
	}
	instanceType.Materialize()
	anyBase := newAnyBaseInstance()
	instanceType.BaseTypes = append(instanceType.Bases(), anyBase)
	c.inheritBaseIndexSignatures(instanceType, anyBase)
}

// isAnyBaseInstance reports whether t was made by newAnyBaseInstance.
func isAnyBaseInstance(t types.Type) bool {
	obj, ok := t.(*types.ObjectType)
	return ok && len(obj.IndexSigs()) == 1 && obj.IndexSigs()[0] == anyBaseIndexSignature && !obj.IsClassInstance()
}

// dropAnyBase undoes the any base a class was given while the binding its
// extends clause names had no type yet, before the real base is wired.
func dropAnyBase(instanceType *types.ObjectType) {
	bases := instanceType.Bases()
	for i, base := range bases {
		if !isAnyBaseInstance(base) {
			continue
		}
		instanceType.Materialize()
		instanceType.BaseTypes = append(append([]types.Type(nil), bases[:i]...), bases[i+1:]...)
		var sigs []*types.IndexSignature
		for _, sig := range instanceType.IndexSigs() {
			if sig != anyBaseIndexSignature {
				sigs = append(sigs, sig)
			}
		}
		instanceType.IndexSignatures = sigs
		return
	}
}

// hasBaseType reports whether t is base or inherits from it.
func hasBaseType(t types.Type, base *types.ObjectType) bool {
	seen := map[*types.ObjectType]bool{}
	var reaches func(t types.Type) bool
	reaches = func(t types.Type) bool {
		obj, ok := t.(*types.ObjectType)
		if !ok || obj == nil || seen[obj] {
			return false
		}
		if obj == base {
			return true
		}
		seen[obj] = true
		for _, b := range obj.Bases() {
			if reaches(b) {
				return true
			}
		}
		return false
	}
	return reaches(t)
}

// inheritBaseIndexSignatures gives a class the index signatures of its base
// that it does not declare itself.
func (c *Checker) inheritBaseIndexSignatures(target *types.ObjectType, base types.Type) {
	obj, ok := c.resolveStructural(base).(*types.ObjectType)
	if !ok || obj == nil || len(obj.IndexSigs()) == 0 {
		return
	}
	target.Materialize()
	target.IndexSignatures = inheritIndexSignatures(target.IndexSigs(), []*types.ObjectType{obj})
}

// readsUndeclaredName reports whether the callee expr starts at a name that a
// later pass declares: Tag in `Tag("Foo")<Foo>()`.
func (c *Checker) readsUndeclaredName(expr parser.Expression) bool {
	for {
		switch e := expr.(type) {
		case *parser.CallExpression:
			expr = e.Function
		case *parser.MemberExpression:
			expr = e.Object
		case *parser.IndexExpression:
			expr = e.Left
		case *parser.Identifier:
			_, _, found := c.env.Resolve(e.Value)
			return !found
		default:
			return false
		}
	}
}

// awaitsDeclaration reports whether an extends clause's expression may read a
// binding whose type only a later pass knows.
func awaitsDeclaration(expr parser.Expression) bool {
	switch expr.(type) {
	case *parser.CallExpression, *parser.MemberExpression, *parser.IndexExpression:
		return true
	}
	return false
}
