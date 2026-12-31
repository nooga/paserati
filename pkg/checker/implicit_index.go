package checker

import (
	"fmt"
	"strings"

	"github.com/nooga/paserati/pkg/errors"
	"github.com/nooga/paserati/pkg/parser"
	"github.com/nooga/paserati/pkg/types"
	"github.com/nooga/paserati/pkg/vm"
)

// reportImplicitAnyIndex is tsc's noImplicitAny report for `obj["name"]`
// naming no member of an object type without index signatures (the access
// is any): a close member name is suggested (TS2551), otherwise TS7053. An
// object literal indexed directly has no such member at all (TS2339).
func (c *Checker) reportImplicitAnyIndex(node *parser.IndexExpression, base *types.ObjectType, objectText, name string, indexType types.Type) {
	if !c.noImplicitAny || len(base.IndexSigs()) > 0 {
		return
	}
	if _, exists := c.resolveObjectMemberForDestructuring(base, name); exists {
		return
	}
	if _, isLiteral := node.Left.(*parser.ObjectLiteral); isLiteral {
		c.addErrorAtStart(node, errors.TS2339, fmt.Sprintf("Property '%s' does not exist on type '%s'.", name, objectText))
		return
	}
	if suggestion := getSpellingSuggestion(name, c.memberNames(base)); suggestion != "" {
		c.addErrorWithCode(node.Index, errors.TS2551, fmt.Sprintf("Property '%s' does not exist on type '%s'. Did you mean '%s'?", name, objectText, suggestion))
		return
	}
	c.addErrorAtStart(node, "TS7053", fmt.Sprintf("Element implicitly has an 'any' type because expression of type '%s' can't be used to index type '%s'.\n  Property '%s' does not exist on type '%s'.", indexType.String(), objectText, name, objectText))
}

// reportUnindexableKey is the same report for a key that is a string or
// number, or a number literal naming no member: with no index signature that
// applies, the element is implicitly any (TS7053).
// FIXME: symbol keys are not reported; unique symbols have no type of their
// own here, so a key that does name a member cannot be told apart.
func (c *Checker) reportUnindexableKey(node *parser.IndexExpression, base *types.ObjectType, objectText string, indexType types.Type) {
	if !c.noImplicitAny || base.Incomplete() {
		return
	}
	for name := range base.GetEffectiveProperties() {
		if strings.HasPrefix(name, "__COMPUTED_PROPERTY__") {
			// `{ [k]: v }` with k a string has a string index signature in
			// tsc, a property with a synthetic name here.
			return
		}
	}
	if key, ok := wellKnownSymbolKey(node.Index); ok {
		if _, exists := base.EffectiveProperty(key); exists {
			return // a program's own `Symbol`, whose Symbol.foo is a string
		}
	}
	detail := ""
	if lit, ok := indexType.(*types.LiteralType); ok && lit.Value.IsNumber() {
		name := jsNumberKey(vm.AsNumber(lit.Value))
		if _, exists := c.resolveObjectMemberForDestructuring(base, name); exists {
			return
		}
		detail = fmt.Sprintf("Property '%s' does not exist on type '%s'.", name, objectText)
		if _, isLiteral := node.Left.(*parser.ObjectLiteral); isLiteral {
			c.addErrorWithCode(node, errors.TS2339, detail)
			return
		}
	} else if indexType == types.String || indexType == types.Number {
		if _, isLiteral := node.Left.(*parser.ObjectLiteral); isLiteral {
			return // any of the literal's own properties
		}
		detail = fmt.Sprintf("No index signature with a parameter of type '%s' was found on type '%s'.", indexType.String(), objectText)
	} else {
		return
	}
	for _, sig := range base.IndexSigs() {
		if sig.KeyType == types.Number {
			c.addErrorWithCode(node.Index, "TS7015", "Element implicitly has an 'any' type because index expression is not of type 'number'.")
			return
		}
	}
	c.addErrorWithCode(node, "TS7053", fmt.Sprintf("Element implicitly has an 'any' type because expression of type '%s' can't be used to index type '%s'.\n  %s", indexType.String(), objectText, detail))
}

// jsNumberKey is the property name a number denotes, its JavaScript ToString
// (Infinity, 1e-7, 1e+21).
func jsNumberKey(f float64) string {
	return vm.NumberValue(f).ToString()
}

func (c *Checker) reportTupleBounds(node *parser.IndexExpression, base *types.TupleType, index int) {
	c.addErrorWithCode(node.Index, errors.TS2493, fmt.Sprintf("Tuple type '%s' of length '%d' has no element at index '%d'.", base.String(), len(base.ElementTypes), index))
}
