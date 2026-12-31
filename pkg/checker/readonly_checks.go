package checker

import (
	"fmt"
	"strconv"

	"github.com/nooga/paserati/pkg/errors"
	"github.com/nooga/paserati/pkg/parser"
	"github.com/nooga/paserati/pkg/types"
)

// setReadonlyProperty records (or clears) a property's readonly flag.
func setReadonlyProperty(obj *types.ObjectType, name string, readonly bool) {
	if obj.ReadOnlyProps() == nil {
		if !readonly {
			return
		}
		obj.Materialize()
		obj.ReadOnlyProperties = map[string]bool{}
	}
	if readonly {
		obj.ReadOnlyProps()[name] = true
	} else {
		delete(obj.ReadOnlyProps(), name)
	}
}

// checkReadonlyAssignmentTarget reports a write (=, op=, ++, --) to a
// read-only property or index: TS2540 for a named property, TS2542 for a
// readonly index signature or array. It returns whether the target is
// unusable (TS2540: tsc types it as an error); after TS2542 the index type
// still applies, so the assigned value is checked against it.
func (c *Checker) checkReadonlyAssignmentTarget(target parser.Expression) bool {
	var objectExpr parser.Expression
	var name string
	named := false
	switch t := target.(type) {
	case *parser.MemberExpression:
		objectExpr = t.Object
		if t.Property == nil {
			return false
		}
		name, named = c.extractPropertyName(t.Property), true
	case *parser.IndexExpression:
		objectExpr = t.Left
		switch idx := t.Index.(type) {
		case *parser.StringLiteral:
			name, named = idx.Value, true
		case *parser.NumberLiteral:
			name, named = strconv.FormatFloat(idx.Value, 'f', -1, 64), true
		default:
			if members := keysNamed(c.keyType(t.Index.GetComputedType())); len(members) > 0 {
				return c.checkReadonlyKeys(t, members)
			}
		}
	default:
		return false
	}
	objectType := objectExpr.GetComputedType()
	if objectType == nil {
		return false
	}

	if named {
		if !c.isReadonlyProperty(objectType, name, 0) {
			if !c.hasProperty(objectType, name) && c.hasReadonlyIndex(objectType, name) {
				c.addErrorWithCode(target, errors.TS2542, fmt.Sprintf("Index signature in type '%s' only permits reading.", objectType.String()))
			}
			return false
		}
		// A class's readonly fields are assignable in its own constructor
		// (not a derived class's).
		if c.currentClassContext != nil &&
			c.currentClassContext.ContextType == types.AccessContextConstructor &&
			c.isThisExpression(objectExpr) && c.declaredByCurrentClass(objectType, name) && !isGetterOnly(objectType, name) {
			return false
		}
		at := target
		if index, ok := target.(*parser.IndexExpression); ok {
			at = index.Index
		}
		c.addErrorWithCode(at, errors.TS2540, fmt.Sprintf("Cannot assign to '%s' because it is a read-only property.", name))
		return true
	}
	if c.hasReadonlyIndex(objectType, "") {
		c.addErrorWithCode(target, errors.TS2542, fmt.Sprintf("Index signature in type '%s' only permits reading.", objectType.String()))
	}
	return false
}

// isReadonlyProperty reports whether writing property name of t is
// rejected: readonly members of object types, interfaces and classes
// (inherited too), Readonly<T> and other mapped types, `as const` objects,
// and the elements and length of readonly tuples and arrays.
func (c *Checker) isReadonlyProperty(t types.Type, name string, depth int) bool {
	if t == nil || depth > 10 {
		return false
	}
	if enum, ok := t.(*types.EnumType); ok {
		_, member := enum.Members[name]
		return member
	}
	t = c.apparentType(c.rel.GetWidenedType(t))
	switch tt := t.(type) {
	case *types.ReadonlyType:
		switch inner := tt.InnerType.(type) {
		case *types.TupleType:
			if name == "length" {
				return true
			}
			i, err := strconv.Atoi(name)
			return err == nil && i >= 0 && (i < len(inner.ElementTypes) || inner.RestElementType != nil)
		case *types.ArrayType:
			return name == "length"
		case *types.ObjectType:
			if _, ok := inner.EffectiveProperty(name); ok {
				return true
			}
		}
		return c.isReadonlyProperty(tt.InnerType, name, depth+1)
	case *types.ObjectType:
		return c.objectPropertyReadonly(tt, name, depth)
	case *types.UnionType:
		for _, m := range tt.Types {
			if c.isReadonlyProperty(m, name, depth+1) {
				return true
			}
		}
	case *types.IntersectionType:
		// Writable if any constituent declaring it declares it writable.
		declared, readonly := 0, 0
		for _, m := range tt.Types {
			if c.hasProperty(m, name) {
				declared++
				if c.isReadonlyProperty(m, name, depth+1) {
					readonly++
				}
			}
		}
		return declared > 0 && readonly == declared
	}
	return false
}

func (c *Checker) objectPropertyReadonly(obj *types.ObjectType, name string, depth int) bool {
	if propType, own := obj.Props()[name]; own {
		if obj.ReadOnlyProps()[name] || types.IsReadonlyType(propType) {
			return true
		}
		if obj.ClassMeta != nil {
			if info := obj.ClassMeta.GetMemberAccess(name); info != nil && info.IsReadonly {
				return true
			}
		}
		return false
	}
	for _, base := range obj.Bases() {
		if c.hasProperty(base, name) {
			return c.isReadonlyProperty(base, name, depth+1)
		}
	}
	return false
}

// hasProperty reports whether t declares property name (own or inherited).
func (c *Checker) hasProperty(t types.Type, name string) bool {
	switch tt := c.apparentType(c.rel.GetWidenedType(t)).(type) {
	case *types.ObjectType:
		_, ok := tt.EffectiveProperty(name)
		return ok
	case *types.ReadonlyType:
		return c.hasProperty(tt.InnerType, name)
	}
	return false
}

// hasReadonlyIndex reports whether writes through t's index signature are
// rejected: readonly arrays and `readonly [k: K]: V` signatures. A non-empty
// name restricts it to the signatures that name could match.
func (c *Checker) hasReadonlyIndex(t types.Type, name string) bool {
	switch tt := c.apparentType(c.rel.GetWidenedType(t)).(type) {
	case *types.ReadonlyType:
		switch tt.InnerType.(type) {
		case *types.ArrayType:
			return true
		case *types.TupleType:
			return name == ""
		}
		return c.hasReadonlyIndex(tt.InnerType, name)
	case *types.ObjectType:
		for _, sig := range tt.IndexSigs() {
			if !sig.Readonly {
				continue
			}
			if name == "" || sig.KeyType == types.String || sig.KeyType == types.Any {
				return true
			}
			if sig.KeyType == types.Number {
				if _, err := strconv.ParseFloat(name, 64); err == nil {
					return true
				}
			}
		}
	}
	return false
}

// hasMutableArrayLikeMember reports whether t, or a member of union t, is a
// mutable array or tuple type.
func hasMutableArrayLikeMember(t types.Type) bool {
	switch tt := t.(type) {
	case *types.ArrayType, *types.TupleType:
		return true
	case *types.UnionType:
		for _, m := range tt.Types {
			if hasMutableArrayLikeMember(m) {
				return true
			}
		}
	}
	return false
}

// declaredByCurrentClass reports whether the class being checked declares
// property name itself, rather than inheriting it (unknown counts as own).
func (c *Checker) declaredByCurrentClass(objectType types.Type, name string) bool {
	obj, ok := objectType.(*types.ObjectType)
	if !ok || obj.ClassMeta == nil || c.currentClassContext == nil {
		return true
	}
	declarer := declaringClassName(obj, name)
	return declarer == "" || declarer == c.currentClassContext.CurrentClassName
}

// isGetterOnly reports whether a class declares name as a get accessor with
// no set accessor.
func isGetterOnly(objectType types.Type, name string) bool {
	obj, ok := objectType.(*types.ObjectType)
	if !ok || obj.ClassMeta == nil {
		return false
	}
	info := obj.GetMemberAccessInfo(name)
	return info != nil && info.IsGetter && !info.IsSetter
}

// checkReadonlyKeys checks a write to `o[k]` with k one of several names:
// each that is read-only is reported.
func (c *Checker) checkReadonlyKeys(target *parser.IndexExpression, keys []types.Type) bool {
	objectType := target.Left.GetComputedType()
	if objectType == nil {
		return false
	}
	denied := false
	for _, key := range keys {
		name := keyName(key)
		if name == "" {
			if c.hasReadonlyIndex(objectType, "") {
				c.addErrorWithCode(target, errors.TS2542, fmt.Sprintf("Index signature in type '%s' only permits reading.", objectType.String()))
			}
			continue
		}
		switch {
		case c.isReadonlyProperty(objectType, name, 0):
			c.addErrorWithCode(target.Index, errors.TS2540, fmt.Sprintf("Cannot assign to '%s' because it is a read-only property.", name))
			denied = true
		case !c.hasProperty(objectType, name) && c.hasReadonlyIndex(objectType, name):
			c.addErrorWithCode(target, errors.TS2542, fmt.Sprintf("Index signature in type '%s' only permits reading.", objectType.String()))
		}
	}
	return denied
}
