package compiler

import "github.com/nooga/paserati/pkg/parser"

// mergedNamespaceBodies maps each namespace body to the other bodies of the
// same namespace: `namespace M { ... } namespace M { ... }` is one namespace,
// and what a body exports is in scope in all of them. Only exported nested
// namespaces merge across bodies.
func mergedNamespaceBodies(stmts []parser.Statement) map[*parser.BlockStatement][]*parser.BlockStatement {
	merged := map[*parser.BlockStatement][]*parser.BlockStatement{}
	var walk func(scopes [][]parser.Statement)
	walk = func(scopes [][]parser.Statement) {
		exported := map[string][]*parser.BlockStatement{}
		var groups []map[string][]*parser.BlockStatement
		for _, scope := range scopes {
			local := map[string][]*parser.BlockStatement{}
			for _, stmt := range scope {
				into := local
				if exp, ok := stmt.(*parser.ExportNamedDeclaration); ok && exp != nil {
					stmt, into = exp.Declaration, exported
				}
				ns, ok := stmt.(*parser.NamespaceDeclaration)
				if !ok || ns == nil || ns.Name == nil || ns.Body == nil || ns.Declare || ns.AmbientModule {
					continue
				}
				if ns.IsExported {
					into = exported
				}
				into[ns.Name.Value] = append(into[ns.Name.Value], ns.Body)
			}
			groups = append(groups, local)
		}
		for _, group := range append(groups, exported) {
			for _, bodies := range group {
				inner := make([][]parser.Statement, len(bodies))
				for i, body := range bodies {
					inner[i] = body.Statements
					for j, other := range bodies {
						if i != j {
							merged[body] = append(merged[body], other)
						}
					}
				}
				walk(inner)
			}
		}
	}
	walk([][]parser.Statement{stmts})
	return merged
}

// namespaceLocalNames are the names a namespace body declares for itself: they
// hide what the namespace's other bodies export.
func namespaceLocalNames(body *parser.BlockStatement) map[string]bool {
	names := map[string]bool{}
	for _, stmt := range body.Statements {
		switch d := stmt.(type) {
		case *parser.ClassDeclaration:
			if d.Name != nil {
				names[d.Name.Value] = true
			}
		case *parser.NamespaceDeclaration:
			if d.Name != nil {
				names[d.Name.Value] = true
			}
		case *parser.ExpressionStatement:
			if fn, ok := d.Expression.(*parser.FunctionLiteral); ok && fn.Name != nil {
				names[fn.Name.Value] = true
			} else if en, ok := d.Expression.(*parser.EnumDeclaration); ok && en.Name != nil {
				names[en.Name.Value] = true
			}
		case *parser.ExportNamedDeclaration, nil:
		default:
			for _, name := range parser.DeclaredNames(stmt) {
				names[name] = true
			}
		}
	}
	return names
}
