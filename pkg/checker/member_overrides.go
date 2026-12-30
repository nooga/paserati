package checker

import (
	"fmt"
	"maps"
	"slices"

	"github.com/nooga/paserati/pkg/errors"
	"github.com/nooga/paserati/pkg/parser"
	"github.com/nooga/paserati/pkg/types"
)

// memberKind is how a class declares an instance member, as tsc's symbol
// flags tell them apart: a property, a getter, a setter, or a method. An
// accessor pair, and an `accessor` field, is a getter and a setter.
type memberKind uint8

const (
	kindProperty memberKind = 1 << iota
	kindGetter
	kindSetter
	kindMethod

	kindAccessor = kindGetter | kindSetter
)

// classMemberKind is a class's declaration of an instance member.
type classMemberKind struct {
	kind memberKind
	// open is set for a member that a property or an accessor may override
	// alike: an abstract one without an initializer.
	open bool
	// node is the name of the first declaration, and text its source text.
	node parser.Expression
	text string
}

// classKey identifies a class by where its body is, so that every
// instantiation of a generic class finds the same record.
type classKey struct {
	file  string
	start int
}

// memberKindsOf returns the member kinds recorded for a class.
func (c *Checker) memberKindsOf(meta *types.ClassMetadata) map[string]classMemberKind {
	file, start, _, ok := classSite(meta)
	if !ok {
		return nil
	}
	return c.classMemberKinds[classKey{file, start}]
}

func classMemberName(key parser.Expression) (name, text string) {
	switch k := key.(type) {
	case *parser.Identifier:
		if len(k.Value) > 0 && k.Value[0] == '#' {
			return "", ""
		}
		return k.Value, k.Value
	case *parser.StringLiteral:
		return k.Value, "'" + k.Value + "'"
	}
	return "", ""
}

// recordClassMemberKinds notes the kind of each public or protected instance
// member body declares, for checkMemberKindOverrides.
func (c *Checker) recordClassMemberKinds(body *parser.ClassBody, instanceType *types.ObjectType) {
	if body == nil || instanceType == nil || instanceType.ClassMeta == nil {
		return
	}
	kinds := map[string]classMemberKind{}
	add := func(key parser.Expression, kind memberKind, open bool) {
		name, text := classMemberName(key)
		if name == "" {
			return
		}
		k, seen := kinds[name]
		if !seen {
			k = classMemberKind{node: key, text: text, open: open}
		}
		k.kind |= kind
		k.open = k.open && open
		kinds[name] = k
	}
	accessorKind := func(kind string) memberKind {
		switch kind {
		case "getter":
			return kindGetter
		case "setter":
			return kindSetter
		case "constructor":
			return 0
		}
		return kindMethod
	}
	for _, prop := range body.Properties {
		if prop == nil || prop.IsStatic || prop.IsPrivate || prop.FromThisAssignment {
			continue
		}
		kind := kindProperty
		if prop.IsAccessor {
			kind = kindAccessor
		}
		add(prop.Key, kind, prop.IsAbstract && prop.Value == nil)
	}
	for _, m := range body.Methods {
		if m != nil && !m.IsStatic && !m.IsPrivate {
			if kind := accessorKind(m.Kind); kind != 0 {
				add(m.Key, kind, false)
			}
		}
	}
	for _, m := range body.MethodSigs {
		if m != nil && !m.IsStatic && !m.IsPrivate {
			if kind := accessorKind(m.Kind); kind != 0 {
				add(m.Key, kind, m.IsAbstract)
			}
		}
	}
	file, start, _, ok := classSite(instanceType.ClassMeta)
	if !ok {
		return
	}
	if c.classMemberKinds == nil {
		c.classMemberKinds = map[classKey]map[string]classMemberKind{}
	}
	c.classMemberKinds[classKey{file, start}] = kinds
}

// inheritedMemberKind finds how the first class in t's chain that declares
// name does so. A member of a type that is not a class's is not found.
func (c *Checker) inheritedMemberKind(t types.Type, name string, depth int) (classMemberKind, bool) {
	obj, ok := c.resolveStructural(t).(*types.ObjectType)
	if !ok || obj.ClassMeta == nil || depth > 32 {
		return classMemberKind{}, false
	}
	if k, ok := c.memberKindsOf(obj.ClassMeta)[name]; ok {
		return k, true
	}
	if obj.ClassMeta.GetMemberAccess(name) != nil {
		return classMemberKind{}, false
	}
	return c.basesMemberKind(obj, name, depth+1)
}

// basesMemberKind finds how the base class of obj declares name. For a class
// extending an intersection (`extends Mix(A, B)`) it combines the parts that
// have the member, as tsc's createUnionOrIntersectionProperty does: they are
// an accessor only when all are the same accessor, and one open part is
// enough.
func (c *Checker) basesMemberKind(obj *types.ObjectType, name string, depth int) (classMemberKind, bool) {
	var found classMemberKind
	any := false
	for _, base := range c.extendedBases(obj) {
		k, ok := c.inheritedMemberKind(base, name, depth)
		if !ok {
			if b, isObj := c.resolveStructural(base).(*types.ObjectType); isObj {
				if _, has := b.EffectiveProperty(name); has {
					return classMemberKind{}, false // declared some other way
				}
			}
			continue
		}
		if !any {
			found, any = k, true
			continue
		}
		if k.kind != found.kind {
			found.kind = kindProperty
		}
		found.open = found.open || k.open
	}
	return found, any
}

// checkMemberKindOverrides reports an instance member that overrides a base
// class member of another kind: a property an accessor (TS2610) or the
// reverse (TS2611), an accessor a method (TS2423), a method an accessor
// (TS2426) or a property (TS2425). It is the second half of tsc's
// checkKindsOfPropertyMemberOverrides.
func (c *Checker) checkMemberKindOverrides(className string, instanceType *types.ObjectType) {
	if instanceType == nil || instanceType.ClassMeta == nil || len(instanceType.Bases()) == 0 {
		return
	}
	own := c.memberKindsOf(instanceType.ClassMeta)
	baseName := instanceType.Bases()[0].String()
	for _, name := range slices.Sorted(maps.Keys(own)) {
		k := own[name]
		base, ok := c.basesMemberKind(instanceType, name, 0)
		if !ok {
			continue
		}
		var code, message string
		switch isMethod, baseIsMethod := k.kind&kindMethod != 0, base.kind&kindMethod != 0; {
		case !isMethod && !baseIsMethod:
			if base.open {
				continue
			}
			switch isProp, baseIsProp := k.kind == kindProperty, base.kind == kindProperty; {
			case isProp && !baseIsProp:
				code, message = errors.TS2610, fmt.Sprintf(
					"'%s' is defined as an accessor in class '%s', but is overridden here in '%s' as an instance property.", k.text, baseName, className)
			case !isProp && baseIsProp:
				code, message = errors.TS2611, fmt.Sprintf(
					"'%s' is defined as a property in class '%s', but is overridden here in '%s' as an accessor.", k.text, baseName, className)
			}
		case baseIsMethod && k.kind&kindAccessor != 0:
			code, message = errors.TS2423, fmt.Sprintf(
				"Class '%s' defines instance member function '%s', but extended class '%s' defines it as instance member accessor.", baseName, name, className)
		case !baseIsMethod && base.kind&kindAccessor != 0:
			code, message = errors.TS2426, fmt.Sprintf(
				"Class '%s' defines instance member accessor '%s', but extended class '%s' defines it as instance member function.", baseName, name, className)
		case !baseIsMethod:
			code, message = errors.TS2425, fmt.Sprintf(
				"Class '%s' defines instance member property '%s', but extended class '%s' defines it as instance member function.", baseName, name, className)
		}
		if code != "" {
			c.addErrorAtStart(k.node, code, message)
		}
	}
}

// extendedBases returns the bases obj has from its extends clause, without
// the interfaces it implements.
func (c *Checker) extendedBases(obj *types.ObjectType) []types.Type {
	bases := obj.Bases()
	if obj.ClassMeta == nil || obj.ClassMeta.SuperClassName == "" || len(bases) == 0 {
		return nil
	}
	n := 1
	if ctor, ok := obj.ClassMeta.SuperConstructorType.(*types.ObjectType); ok {
		n = max(1, len(intersectionInstanceParts(ctor)))
	}
	return bases[:min(n, len(bases))]
}

func isAccessorSignature(sig *parser.MethodSignature) bool {
	return sig.Kind == "getter" || sig.Kind == "setter"
}

// addAccessorSignatures adds the accessors a class declares without a body,
// ambient or abstract, as properties of target: of the getter's return type,
// else the setter's parameter type, and read-only without a setter.
func (c *Checker) addAccessorSignatures(body *parser.ClassBody, static bool, target *types.ObjectType) {
	if body == nil {
		return
	}
	type accessor struct {
		get, set *parser.MethodSignature
	}
	var order []string
	byName := map[string]*accessor{}
	for _, sig := range body.MethodSigs {
		if sig == nil || !isAccessorSignature(sig) || sig.IsStatic != static || sig.Key == nil ||
			!sig.IsAbstract && body != c.ambientClassBody {
			continue
		}
		name, known := getMethodKeyString(sig.Key)
		if !known {
			continue
		}
		a := byName[name]
		if a == nil {
			a = &accessor{}
			byName[name] = a
			order = append(order, name)
		}
		if sig.Kind == "getter" {
			a.get = sig
		} else {
			a.set = sig
		}
	}
	for _, name := range order {
		if _, exists := target.Props()[name]; exists {
			continue // one with a body, already added
		}
		a := byName[name]
		var t types.Type = types.Any
		first := a.get
		if a.get != nil && a.get.ReturnTypeAnnotation != nil {
			if fn, ok := c.inferMethodTypeFromSignature(a.get).(*types.ObjectType); ok {
				t = fn.CallSigs()[0].ReturnType
			}
		} else if a.set != nil {
			if fn, ok := c.inferMethodTypeFromSignature(a.set).(*types.ObjectType); ok && len(fn.CallSigs()[0].ParameterTypes) > 0 {
				t = fn.CallSigs()[0].ParameterTypes[0]
			}
		}
		if first == nil {
			first = a.set
		}
		access := c.getAccessLevel(first.IsPublic, first.IsPrivate, first.IsProtected)
		target.WithClassMember(name, t, access, static, a.set == nil)
		if a.get != nil && a.set != nil {
			c.setAccessorWriteType(target, name, setterTakes(c.inferMethodTypeFromSignature(a.set), a.set.Parameters))
		}
		if a.set == nil {
			setReadonlyProperty(target, name, true)
		}
	}
}
