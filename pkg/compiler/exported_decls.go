package compiler

import "github.com/nooga/paserati/pkg/parser"

// VarDeclaredNames is the VarDeclaredNames of a statement list without its
// function declarations: every `var` binding, including those nested in
// blocks and loops but not in nested functions. Hosts use it for
// GlobalDeclarationInstantiation of a new Script.
func VarDeclaredNames(stmts []parser.Statement) []string {
	return collectVarDeclarations(stmts)
}
