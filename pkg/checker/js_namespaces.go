package checker

import (
	"github.com/nooga/paserati/pkg/parser"
	"github.com/nooga/paserati/pkg/types"
)

// declareImplicitJSNamespaces declares the names that a JavaScript file's
// top-level `X.p = v` assignments root at an identifier nothing declares:
// tsc's binder makes such an assignment declare X as a namespace-like object
// (bindPotentiallyMissingNamespaces), so X is neither "cannot find name" nor
// a type error to assign members to.
// FIXME: X is any; tsc types it as the object of its assigned members.
func (c *Checker) declareImplicitJSNamespaces(program *parser.Program, env *Environment) {
	if !c.jsSource || programHasModuleSyntax(program) {
		return
	}
	var roots []string
	seen := map[string]bool{}
	for _, stmt := range program.Statements {
		es, ok := stmt.(*parser.ExpressionStatement)
		if !ok {
			continue
		}
		as, ok := es.Expression.(*parser.AssignmentExpression)
		if !ok || as.Operator != "=" {
			continue
		}
		if root := assignmentRootIdentifier(as.Left); root != "" && !seen[root] {
			seen[root] = true
			roots = append(roots, root)
		}
	}
	if len(roots) == 0 {
		return
	}
	declared := declaredNamesIn(program)
	for _, name := range roots {
		if declared[name] || name == "exports" || name == "module" || name == "require" || name == "this" {
			continue
		}
		if _, _, found := env.Resolve(name); found {
			continue
		}
		env.Define(name, types.Any, false)
	}
}

// assignmentRootIdentifier is the identifier at the root of a property
// assignment target `X.a.b` (at least one member deep), or "".
func assignmentRootIdentifier(left parser.Expression) string {
	m, ok := left.(*parser.MemberExpression)
	if !ok {
		return ""
	}
	var cur parser.Expression = m
	for {
		switch e := cur.(type) {
		case *parser.MemberExpression:
			cur = e.Object
		case *parser.Identifier:
			return e.Value
		default:
			return ""
		}
	}
}

// declaredNamesIn is every name the program declares in any scope: variables,
// functions, classes and parameters.
func declaredNamesIn(program *parser.Program) map[string]bool {
	names := map[string]bool{}
	addDecls := func(decls []*parser.VarDeclarator) {
		for _, d := range decls {
			if d != nil && d.Name != nil {
				names[d.Name.Value] = true
			}
		}
	}
	forEachDescendant(program, func(n parser.Node) {
		switch d := n.(type) {
		case *parser.VarStatement:
			addDecls(d.Declarations)
		case *parser.LetStatement:
			addDecls(d.Declarations)
		case *parser.ConstStatement:
			addDecls(d.Declarations)
		case *parser.ClassDeclaration:
			if d.Name != nil {
				names[d.Name.Value] = true
			}
		case *parser.FunctionLiteral:
			if d.Name != nil {
				names[d.Name.Value] = true
			}
			for _, p := range d.Parameters {
				if p != nil && p.Name != nil {
					names[p.Name.Value] = true
				}
			}
		}
	})
	for _, name := range parser.VarDeclaredNames(program.Statements) {
		names[name] = true
	}
	return names
}
