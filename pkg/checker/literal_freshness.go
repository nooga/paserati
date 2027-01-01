package checker

import (
	"slices"

	"github.com/nooga/paserati/pkg/parser"
	"github.com/nooga/paserati/pkg/types"
)

// literalWidens reports whether literal type t, the type of expr, widens in a
// mutable position: a `let`, a property of an object literal, an element of
// an array literal. tsc widens only fresh literal types, those of a literal
// written there or inferred from one; a declared or asserted literal type
// (`"a" as const`, a variable of type "a") stays.
func (c *Checker) literalWidens(expr parser.Node, t *types.LiteralType) bool {
	if t.Regular {
		return false
	}
	if c.isWideningLiteral(t) || isFreshLiteralExpression(expr) {
		return true
	}
	switch e := expr.(type) {
	case *parser.SatisfiesExpression:
		return c.literalWidens(e.Expression, t)
	case *parser.Identifier, *parser.MemberExpression, *parser.IndexExpression:
		// A reference narrowed to a literal its declared type does not name
		// (`s === "a"` with s: string) has the type of that literal.
		key := expressionToNarrowingKey(e.(parser.Expression))
		if key == "" {
			return false
		}
		declared := c.declaredTypeOfRef(key)
		return declared != nil && !namesLiteral(declared)
	case *parser.CallExpression:
		// A generic call returns what it inferred, often from a literal. A
		// written type argument is a declared type, and what a parameter
		// takes for its constraint or `const` stays too.
		sig := onlyCallSignature(e.Function.GetComputedType())
		if sig == nil {
			return len(e.TypeArguments) == 0
		}
		if _, declared := sig.ReturnType.(*types.LiteralType); declared || len(e.TypeArguments) > 0 {
			return false
		}
		if tp, ok := sig.ReturnType.(*types.TypeParameterType); ok && tp.Parameter != nil {
			return !tp.Parameter.Const && !hasPrimitiveConstraint(tp.Parameter.Constraint)
		}
		return true
	}
	return false
}

// widenCallLiterals is t, the type of an initializer of a mutable variable or
// property, with the literals a generic call inferred from literals widened:
// `let x = pick("a", "b")` declares a string.
func (c *Checker) widenCallLiterals(initializer parser.Node, t types.Type) types.Type {
	union, ok := t.(*types.UnionType)
	if !ok {
		return t
	}
	parts := make([]types.Type, len(union.Types))
	changed := false
	for i, m := range union.Types {
		parts[i] = m
		if c.isWideningLiteral(m) {
			parts[i], changed = c.rel.GetWidenedType(m), true
		}
	}
	if !changed {
		return t
	}
	return types.NewUnionType(parts...)
}

// namesLiteral reports whether t can be written only with a literal type: it
// is one, has one as a member, or is a kind of type that may resolve to one.
func namesLiteral(t types.Type) bool {
	switch tt := t.(type) {
	case *types.Primitive:
		return false
	case *types.UnionType:
		for _, m := range tt.Types {
			if namesLiteral(m) {
				return true
			}
		}
		return false
	}
	return true
}

// onlyCallSignature is the call signature of a type that has exactly one.
func onlyCallSignature(t types.Type) *types.Signature {
	if obj, ok := t.(*types.ObjectType); ok && len(obj.CallSigs()) == 1 {
		return obj.CallSigs()[0]
	}
	return nil
}

// memberLiteral is the type a literal-typed member of an array or object
// literal has: a literal type that does not widen is marked so.
func (c *Checker) memberLiteral(expr parser.Node, t types.Type) types.Type {
	lit, ok := t.(*types.LiteralType)
	if !ok || lit.Regular || c.literalWidens(expr, lit) {
		return t
	}
	return regularLiteral(lit)
}

// wideningLiteral is t, marked as widening if it is a literal type that is not
// marked as not doing so.
func (c *Checker) wideningLiteral(t types.Type) types.Type {
	lit, ok := t.(*types.LiteralType)
	if !ok || lit.Regular {
		return t
	}
	return &types.LiteralType{Value: lit.Value, Fresh: true}
}

// widenedUnit is what a function that returns t, inferred from its returns,
// has as its return type: one fresh literal or enum member widens, several
// stay (`if (n > 1) return "high"; return "low"` is "high" | "low").
func (c *Checker) widenedUnit(t types.Type) types.Type {
	switch tt := t.(type) {
	case *types.LiteralType:
		if tt.Fresh {
			return c.rel.GetWidenedType(tt)
		}
	case *types.EnumMemberType:
		return types.WidenEnumMember(tt)
	}
	return t
}

// admittedLiteral is t, no longer fresh if it is a literal type or an enum
// member: the contextual type it was checked against admits it.
func admittedLiteral(t types.Type) types.Type {
	switch tt := t.(type) {
	case *types.LiteralType:
		if tt.Fresh {
			return &types.LiteralType{Value: tt.Value, Regular: tt.Regular}
		}
	case *types.EnumMemberType:
		return tt.AsDeclared()
	}
	return t
}

// regularLiteral is t, marked as not widening if it is a literal type.
func regularLiteral(t types.Type) types.Type {
	if lit, ok := t.(*types.LiteralType); ok && !lit.Regular {
		return &types.LiteralType{Value: lit.Value, Regular: true}
	}
	return t
}

// keepRegularLiterals marks the properties of an object literal whose literal
// types do not widen.
func (c *Checker) keepRegularLiterals(node *parser.ObjectLiteral, fields map[string]types.Type) {
	for _, prop := range node.Properties {
		if name, ok := staticPropertyName(prop.Key); ok && fields[name] != nil && fields[name] == prop.Value.GetComputedType() {
			fields[name] = c.memberLiteral(prop.Value, fields[name])
		}
	}
}

// widenElement is the type an element of an array literal contributes.
func (c *Checker) widenElement(expr parser.Node, t types.Type) types.Type {
	if lit, ok := c.memberLiteral(expr, t).(*types.LiteralType); ok && lit.Regular {
		return lit
	}
	if union, ok := t.(*types.UnionType); ok {
		return c.rel.WidenFreshMembers(union)
	}
	return c.rel.DeeplyWidenType(t)
}

// withoutBasedLiterals drops the literal types whose base type is there too:
// [k, "b"] with k: "a" has elements of type string, not string | "a" (tsc's
// literal reduction).
func (c *Checker) withoutBasedLiterals(ts []types.Type) []types.Type {
	return slices.DeleteFunc(slices.Clone(ts), func(t types.Type) bool {
		_, isLiteral := t.(*types.LiteralType)
		return isLiteral && slices.Contains(ts, c.rel.GetWidenedType(t))
	})
}
