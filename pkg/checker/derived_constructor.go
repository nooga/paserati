package checker

import (
	"strings"

	"github.com/nooga/paserati/pkg/parser"
)

// checkDerivedConstructorSuperCall is the super-call part of tsc's
// checkConstructorDeclaration for a class with an extends clause: a
// constructor without a super call is TS2377 (unless the class extends
// null, where one is TS17005); and when the class has initialized instance
// properties, private names or parameter properties (and does not emit
// standard class fields) the call must be a root-level statement (TS2401),
// before anything that uses this or super (TS2376).
func (c *Checker) checkDerivedConstructorSuperCall(superClass parser.Expression, body *parser.ClassBody) {
	if !c.tscCompat || isNilNode(superClass) || body == nil {
		return
	}
	_, extendsNull := superClass.(*parser.NullLiteral)
	needsRootLevel := false
	if c.noStandardClassFields {
		for _, p := range body.Properties {
			if p == nil {
				continue
			}
			if isPrivateKey(p.Key) || (!p.IsStatic && p.Value != nil) {
				needsRootLevel = true
			}
		}
		for _, m := range body.Methods {
			if m != nil && m.Kind != "constructor" && isPrivateKey(m.Key) {
				needsRootLevel = true
			}
		}
	}
	for _, m := range body.Methods {
		if m == nil || m.Kind != "constructor" || m.Value == nil || m.Value.Body == nil {
			continue
		}
		fn := m.Value
		stmts := fn.Body.Statements
		if fn.LoweredParams != nil && fn.LoweredStmts <= len(stmts) {
			stmts = stmts[fn.LoweredStmts:]
		}
		var superCall *parser.CallExpression
		for _, s := range stmts {
			forEachNodeInScope(s, func(n parser.Node) {
				if call, ok := n.(*parser.CallExpression); ok && superCall == nil {
					if _, isSuper := call.Function.(*parser.SuperExpression); isSuper {
						superCall = call
					}
				}
			})
			if superCall != nil {
				break
			}
		}
		if superCall == nil {
			if !extendsNull {
				c.addErrorWithCode(m, "TS2377", "Constructors for derived classes must contain a 'super' call.")
			}
			continue
		}
		if extendsNull {
			c.addErrorWithCode(superCall, "TS17005", "A constructor cannot contain a 'super' call when its class extends 'null'.")
		}
		rootLevel := needsRootLevel
		if !rootLevel && c.noStandardClassFields {
			for _, p := range fn.Parameters {
				if p != nil && (p.IsPublic || p.IsPrivate || p.IsProtected || p.IsReadonly || p.IsOverride) {
					rootLevel = true
				}
			}
		}
		if !rootLevel {
			continue
		}
		isRoot := false
		for _, s := range stmts {
			if es, ok := s.(*parser.ExpressionStatement); ok && es.Expression == superCall {
				isRoot = true
			}
		}
		if !isRoot {
			c.addErrorWithCode(superCall, "TS2401", "A 'super' call must be a root-level statement within a constructor of a derived class that contains initialized properties, parameter properties, or private identifiers.")
			continue
		}
		first := false
		for _, s := range stmts {
			if es, ok := s.(*parser.ExpressionStatement); ok && es.Expression == superCall {
				first = true
				break
			}
			if referencesThisOrSuper(s) {
				break
			}
		}
		if !first {
			c.addErrorWithCode(m, "TS2376", "A 'super' call must be the first statement in the constructor to refer to 'super' or 'this' when a derived class contains initialized properties, parameter properties, or private identifiers.")
		}
	}
}

// referencesThisOrSuper is tsc's nodeImmediatelyReferencesSuperOrThis: a
// this or super outside nested functions (arrow functions included).
func referencesThisOrSuper(node parser.Node) bool {
	found := false
	forEachNodeInScope(node, func(n parser.Node) {
		switch n.(type) {
		case *parser.ThisExpression, *parser.SuperExpression:
			found = true
		}
	})
	return found
}

func isPrivateKey(key parser.Expression) bool {
	id, ok := key.(*parser.Identifier)
	return ok && strings.HasPrefix(id.Value, "#")
}
