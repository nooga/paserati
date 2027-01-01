package checker

import (
	"fmt"
	"strings"

	"github.com/nooga/paserati/pkg/errors"
	"github.com/nooga/paserati/pkg/parser"
	"github.com/nooga/paserati/pkg/types"
)

// Private names (`obj.#x`) are resolved lexically: the innermost enclosing
// class body that declares #x says which member is meant, and the object's
// type must have that very member (tsc's
// lookupSymbolForPrivateIdentifierDeclaration and
// getPrivateIdentifierPropertyOfType). Two classes of the same name, or a
// class and its base both declaring #x, are therefore told apart by where
// the class was declared, never by name.

// recordInstanceDeclSite notes on a class's instance type where its body is.
// Member initializers are checked while the type is still being built, so
// this happens before any member is added.
func (c *Checker) recordInstanceDeclSite(meta *types.ClassMetadata, body *parser.ClassBody) {
	if meta == nil || body == nil || body.Token == nil {
		return
	}
	meta.DeclPosFile = c.currentFilePath()
	meta.DeclPos = body.Token.StartPos + 1
	meta.DeclPosEnd = body.EndPos + 1
}

// inTypeParameterScope reports whether type parameters of an enclosing
// declaration are in scope.
func (c *Checker) inTypeParameterScope() bool {
	for e := c.env; e != nil; e = e.outer {
		if len(e.typeParameters) > 0 {
			return true
		}
	}
	return false
}

// classSite returns the file and extent (byte offsets) of the class body
// meta describes; ok is false when it was not recorded.
func classSite(meta *types.ClassMetadata) (file string, start, end int, ok bool) {
	switch {
	case meta == nil:
		return "", 0, 0, false
	case meta.DeclEnd != 0:
		return meta.DeclFile, meta.DeclStart, meta.DeclEnd, true
	case meta.DeclPos != 0:
		return meta.DeclPosFile, meta.DeclPos - 1, meta.DeclPosEnd - 1, true
	}
	return "", 0, 0, false
}

// isClassBody reports whether meta describes the class with this body, which
// is in the file being checked.
func (c *Checker) isClassBody(meta *types.ClassMetadata, body *parser.ClassBody) bool {
	file, start, _, ok := classSite(meta)
	return ok && body != nil && body.Token != nil && start == body.Token.StartPos && file == c.currentFilePath()
}

// findPrivateMember walks obj and its bases for one that declares the private
// name and satisfies want. Static private names are not inherited.
func findPrivateMember(obj *types.ObjectType, name string, depth int, want func(*types.ObjectType) bool) *types.ObjectType {
	if obj == nil || depth > 32 {
		return nil
	}
	if obj.ClassMeta != nil && obj.ClassMeta.HasMember(name) && want(obj) {
		return obj
	}
	if obj.IsClassConstructor() {
		return nil
	}
	for _, base := range obj.Bases() {
		if b, ok := types.ResolveBaseType(base).(*types.ObjectType); ok {
			if found := findPrivateMember(b, name, depth+1, want); found != nil {
				return found
			}
		}
	}
	return nil
}

// checkPrivateNameAccess types `object.#name` for an object type, reporting
// the ways it can be wrong. handled is false when the access is not one this
// can judge (no class recorded for the type), leaving it to the caller.
func (c *Checker) checkPrivateNameAccess(node *parser.MemberExpression, obj *types.ObjectType) (result types.Type, handled bool) {
	prop, ok := node.Property.(*parser.Identifier)
	if !ok || prop.Token == nil || !strings.HasPrefix(prop.Value, "#") || c.program == nil {
		return nil, false
	}
	name := prop.Value
	body := c.program.PrivateNameDecls[prop.Token]
	if body != nil {
		declarer := findPrivateMember(obj, name, 0, func(o *types.ObjectType) bool { return c.isClassBody(o.ClassMeta, body) })
		if declarer != nil {
			info := declarer.ClassMeta.GetMemberAccess(name)
			if info != nil && info.IsSetter && !info.IsGetter && !c.isDefiniteWrite(node) {
				c.addErrorWithCode(node, errors.TS2806, "Private accessor was defined without a getter.")
			}
			if t := declarer.Props()[name]; t != nil {
				if declarer.IsPropertyOptional(name) {
					t = types.NewUnionType(t, types.Undefined)
				}
				return t, true
			}
			return nil, false
		}
	}

	// The type may still have a private member spelled the same.
	unknownSite := false
	other := findPrivateMember(obj, name, 0, func(o *types.ObjectType) bool {
		if _, _, _, known := classSite(o.ClassMeta); !known {
			unknownSite = true
			return false
		}
		return true
	})
	if other == nil {
		if unknownSite {
			return nil, false
		}
		if _, has := obj.EffectiveProperty(name); has && !obj.IsClassConstructor() {
			return nil, false
		}
		if obj.JSLiteral && !c.noImplicitAny {
			return types.Any, true // open-ended (tsc's isJSLiteralType)
		}
		c.addErrorWithCode(prop, errors.TS2339, fmt.Sprintf("Property '%s' does not exist on type '%s'.", name, obj.String()))
		return types.Any, true
	}
	if body != nil && body.Token != nil {
		file, start, end, _ := classSite(other.ClassMeta)
		if file == c.currentFilePath() && start < body.Token.StartPos && body.Token.StartPos < end {
			c.addErrorWithCode(prop, errors.TS18014, fmt.Sprintf("The property '%s' cannot be accessed on type '%s' within this class because it is shadowed by another private identifier with the same spelling.", name, obj.String()))
			return types.Any, true
		}
	}
	// tsc names the class symbol here, not its declared type.
	c.addErrorWithCode(prop, errors.TS18013, fmt.Sprintf("Property '%s' is not accessible outside class '%s' because it has a private identifier.", name, other.ClassMeta.ClassName))
	return types.Any, true
}

// checkPrivateNameOnAny reports a private name read off an `any` that no
// enclosing class declares: outside any class body tsc refuses it outright,
// inside one it is missing from any.
func (c *Checker) checkPrivateNameOnAny(node *parser.MemberExpression) {
	prop, ok := node.Property.(*parser.Identifier)
	if !ok || prop.Token == nil || c.program == nil {
		return
	}
	inClass, unresolved := c.program.UnresolvedPrivateNames[prop.Token]
	switch {
	case !unresolved:
	case inClass:
		c.addErrorWithCode(prop, errors.TS2339, fmt.Sprintf("Property '%s' does not exist on type 'any'.", prop.Value))
	default:
		c.addErrorWithCode(prop, errors.TS18016, "Private identifiers are not allowed outside class bodies.")
	}
}

// checkPrivateMethodWrite reports an assignment to a private method, which
// tsc decides from the declaration alone, whatever the object's type.
func (c *Checker) checkPrivateMethodWrite(node *parser.MemberExpression) {
	prop, ok := node.Property.(*parser.Identifier)
	if !ok || prop.Token == nil || c.program == nil || c.grammarErrorsSuppressed() {
		return
	}
	body := c.program.PrivateNameDecls[prop.Token]
	if body == nil {
		return
	}
	for _, m := range body.Methods {
		key, isName := m.Key.(*parser.Identifier)
		if !isName || key.Value != prop.Value {
			continue
		}
		if m.Kind == "method" {
			if _, written := c.privateWrites()[node]; written {
				c.addErrorWithCode(prop, errors.TS2803, fmt.Sprintf("Cannot assign to private method '%s'. Private methods are not writable.", prop.Value))
			}
		}
		return
	}
}

// isDefiniteWrite reports whether node is only written, never read: the
// target of `=` or of a destructuring pattern, not of `+=` or `++`.
func (c *Checker) isDefiniteWrite(node *parser.MemberExpression) bool {
	return c.privateWrites()[node]
}

// privateWrites maps the private-name accesses of the current program that
// are assignment targets to whether they are definite (write-only) ones.
func (c *Checker) privateWrites() map[*parser.MemberExpression]bool {
	if c.privateWriteTargets != nil && c.privateWriteProgram == c.program {
		return c.privateWriteTargets
	}
	writes := map[*parser.MemberExpression]bool{}
	c.privateWriteTargets, c.privateWriteProgram = writes, c.program
	var target func(e parser.Expression, definite bool)
	target = func(e parser.Expression, definite bool) {
		if isNilNode(e) {
			return
		}
		switch t := e.(type) {
		case *parser.MemberExpression:
			if id, ok := t.Property.(*parser.Identifier); ok && strings.HasPrefix(id.Value, "#") {
				writes[t] = definite
			}
		case *parser.AssignmentExpression: // a pattern element with a default
			target(t.Left, definite)
		case *parser.SpreadElement:
			target(t.Argument, definite)
		case *parser.ArrayLiteral:
			for _, el := range t.Elements {
				target(el, definite)
			}
		case *parser.ObjectLiteral:
			for _, p := range t.Properties {
				if spread, ok := p.Key.(*parser.SpreadElement); ok {
					target(spread.Argument, definite)
				} else {
					target(p.Value, definite)
				}
			}
		}
	}
	element := func(el *parser.DestructuringElement) {
		if el != nil {
			target(el.Target, true)
		}
	}
	for _, s := range c.program.Statements {
		forEachDescendant(s, func(n parser.Node) {
			switch w := n.(type) {
			case *parser.AssignmentExpression:
				target(w.Left, w.Operator == "=")
			case *parser.UpdateExpression:
				target(w.Argument, false)
			case *parser.ArrayDestructuringAssignment:
				for _, el := range w.Elements {
					element(el)
				}
			case *parser.ObjectDestructuringAssignment:
				for _, p := range w.Properties {
					if p != nil {
						target(p.Target, true)
					}
				}
				element(w.RestProperty)
			case *parser.ForOfStatement:
				if es, ok := w.Variable.(*parser.ExpressionStatement); ok {
					target(es.Expression, true)
				}
			case *parser.ForInStatement:
				if es, ok := w.Variable.(*parser.ExpressionStatement); ok {
					target(es.Expression, true)
				}
			}
		})
	}
	return writes
}
