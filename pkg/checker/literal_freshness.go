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
		// A generic call returns what it inferred, often from a literal.
		sig := onlyCallSignature(e.Function.GetComputedType())
		if sig == nil || len(sig.TypeParameters) > 0 {
			return true
		}
		_, declared := sig.ReturnType.(*types.LiteralType)
		return !declared
	}
	return false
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
	return &types.LiteralType{Value: lit.Value, Regular: true}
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
