package compiler

import (
	"reflect"
	"strings"

	"github.com/nooga/paserati/pkg/lexer"
	"github.com/nooga/paserati/pkg/parser"
)

// Lowering for explicit resource management (ES2026).
//
// `using x = expr;` binds a resource whose disposal must run when the enclosing
// block exits, on every path — normal completion, `return`, `break`, `throw`.
// That is exactly `finally`, so rather than teach the code generator a new
// unwinding mechanism, each block containing `using` declarations is rewritten
// into the equivalent try/finally form before compilation:
//
//	{ before; using a = e; after; }
//
// becomes
//
//	{ before; let a = e; try { after } finally { a?.[Symbol.dispose]() } }
//
// Multiple resources nest, so a failure while acquiring the second still
// disposes the first, and disposal runs in reverse declaration order. This runs
// after type checking, so the checker still sees — and reports on — the
// original `using` declarations.

// lowerUsingDeclarations rewrites every statement list in the program that
// contains `using` declarations. It is a no-op for programs without any.
func lowerUsingDeclarations(program *parser.Program) {
	if program == nil {
		return
	}
	// A `using` declaration cannot be spelled without the word, so source
	// text that lacks it has nothing to lower and skips the walk.
	if program.Source != nil && !strings.Contains(program.Source.Content, "using") {
		return
	}
	w := &usingLowerer{seen: map[uintptr]bool{}}
	w.node(program)
}

// usingLowerer walks the whole AST, so a `using` in any function body is
// lowered wherever that function sits: in a call argument, an object literal,
// a template, a default parameter (#754). seen guards against a node reached
// twice through shared references.
type usingLowerer struct {
	seen map[uintptr]bool
}

var astNodeType = reflect.TypeOf((*parser.Node)(nil)).Elem()

// node rewrites node's own statement list (if it has one) after recursing
// into its children, so inner blocks are lowered first.
func (w *usingLowerer) node(node parser.Node) {
	// Guard against typed-nil interface values: optional AST fields declared as
	// Statement/Expression carry a (*T)(nil), which is non-nil at the interface
	// level but panics on field access.
	if node == nil {
		return
	}
	v := reflect.ValueOf(node)
	if v.Kind() == reflect.Ptr {
		if v.IsNil() || w.seen[v.Pointer()] {
			return
		}
		w.seen[v.Pointer()] = true
	}
	w.children(v)
	switch n := node.(type) {
	case *parser.Program:
		n.Statements = lowerUsingInStatements(hoistTopLevelBindings(n.Statements))
	case *parser.BlockStatement:
		n.Statements = lowerUsingInStatements(n.Statements)
	case *parser.ForOfStatement:
		lowerUsingInLoopVariable(n.Variable, n.Body)
	case *parser.ForInStatement:
		lowerUsingInLoopVariable(n.Variable, n.Body)
	}
}

// children visits every AST node reachable from v's exported fields,
// including nodes held in slices and in embedded or by-value structs.
func (w *usingLowerer) children(v reflect.Value) {
	for v.Kind() == reflect.Ptr || v.Kind() == reflect.Interface {
		if v.IsNil() {
			return
		}
		v = v.Elem()
	}
	if v.Kind() != reflect.Struct {
		return
	}
	t := v.Type()
	for i := 0; i < v.NumField(); i++ {
		if !t.Field(i).IsExported() {
			continue
		}
		w.value(v.Field(i))
	}
}

// value visits one field or slice element.
func (w *usingLowerer) value(f reflect.Value) {
	switch f.Kind() {
	case reflect.Ptr, reflect.Interface:
		if f.IsNil() {
			return
		}
		if f.Type().Implements(astNodeType) || f.Elem().Type().Implements(astNodeType) {
			if n, ok := f.Interface().(parser.Node); ok {
				w.node(n)
				return
			}
		}
		if f.Kind() == reflect.Ptr && f.Elem().Kind() == reflect.Struct {
			// A helper struct that is not a node itself (a class body, a
			// switch case, a catch clause) still holds nodes.
			if w.seen[f.Pointer()] {
				return
			}
			w.seen[f.Pointer()] = true
			w.children(f)
		}
	case reflect.Slice, reflect.Array:
		for j := 0; j < f.Len(); j++ {
			w.value(f.Index(j))
		}
	case reflect.Struct:
		w.children(f)
	}
}

// lowerUsingInLoopVariable handles `for (using d of xs)`. The resource is
// disposed at the end of every iteration, so the binding becomes an ordinary
// one and the loop body is wrapped in a try/finally.
func lowerUsingInLoopVariable(variable parser.Statement, body *parser.BlockStatement) {
	ls, ok := variable.(*parser.LetStatement)
	if !ok || !ls.IsUsing || body == nil || len(ls.Declarations) == 0 {
		return
	}
	d := ls.Declarations[0]
	if d == nil || d.Name == nil {
		return
	}
	// Per spec the dispose method is looked up when the declaration is
	// evaluated, not when disposal runs, so a non-disposable resource must
	// throw before the body runs - and before the try/finally is even
	// entered, so a failed guard never attempts to dispose what it just
	// rejected.
	guard := buildDisposableGuard(ls, d.Name)
	inner := &parser.BlockStatement{Token: body.Token, Statements: body.Statements}
	body.Statements = []parser.Statement{
		guard,
		&parser.TryStatement{
			Token: ls.Token,
			Body:  inner,
			FinallyBlock: &parser.BlockStatement{
				Token:      ls.Token,
				Statements: []parser.Statement{buildDisposeStatement(ls, d.Name)},
			},
		},
	}
	// The binding itself is now an ordinary per-iteration one.
	ls.IsUsing = false
	ls.IsAwaitUsing = false
}

// lowerUsingInStatements splits a statement list at its first `using`
// declaration and wraps everything after it in a try/finally that disposes the
// resource. Statements after the split are lowered recursively, so several
// `using` declarations in one block nest from the outside in.
func lowerUsingInStatements(stmts []parser.Statement) []parser.Statement {
	for i, s := range stmts {
		if forStmt, ok := s.(*parser.ForStatement); ok {
			if lowered := lowerUsingInForInitializer(forStmt); lowered != nil {
				out := make([]parser.Statement, 0, len(stmts))
				out = append(out, stmts[:i]...)
				out = append(out, lowered)
				return append(out, lowerUsingInStatements(stmts[i+1:])...)
			}
			continue
		}
		ls, ok := s.(*parser.LetStatement)
		if !ok || !ls.IsUsing {
			continue
		}
		rest := lowerUsingInStatements(stmts[i+1:])
		lowered := make([]parser.Statement, 0, i+2)
		lowered = append(lowered, stmts[:i]...)
		return append(lowered, buildUsingScope(ls, 0, rest)...)
	}
	return stmts
}

// hoistTopLevelBindings keeps the let and const bindings declared after a
// top-level `using` at top level, where exports and other code expect them:
// lowering moves those statements into a try block, so each becomes a `let`
// declared ahead of the using and an assignment where it stood (as tsc's
// downlevel emit does). Exported bindings stay exported.
func hoistTopLevelBindings(stmts []parser.Statement) []parser.Statement {
	first := -1
	for i, s := range stmts {
		if ls, ok := s.(*parser.LetStatement); ok && ls.IsUsing {
			first = i
			break
		}
	}
	if first < 0 {
		return stmts
	}
	var hoisted, rest []parser.Statement
	for _, s := range stmts[first+1:] {
		var export *parser.ExportNamedDeclaration
		decl := s
		if ex, ok := s.(*parser.ExportNamedDeclaration); ok && ex.Declaration != nil {
			export, decl = ex, ex.Declaration
		}
		var tok *lexer.Token
		var decls []*parser.VarDeclarator
		switch d := decl.(type) {
		case *parser.LetStatement:
			if !d.IsUsing && !d.Declare {
				tok, decls = d.Token, d.Declarations
			}
		case *parser.ConstStatement:
			if !d.Declare {
				tok, decls = d.Token, d.Declarations
			}
		}
		if len(decls) == 0 || !simpleDeclarators(decls) {
			rest = append(rest, s)
			continue
		}
		names := make([]*parser.VarDeclarator, len(decls))
		for i, d := range decls {
			names[i] = &parser.VarDeclarator{Name: &parser.Identifier{Token: d.Name.Token, Value: d.Name.Value}, TypeAnnotation: d.TypeAnnotation, ComputedType: d.ComputedType}
		}
		var binding parser.Statement = &parser.LetStatement{Token: tok, Declarations: names, Name: names[0].Name, TypeAnnotation: names[0].TypeAnnotation}
		if export != nil {
			binding = &parser.ExportNamedDeclaration{Token: export.Token, Declaration: binding}
		}
		hoisted = append(hoisted, binding)
		for _, d := range decls {
			if d.Value != nil {
				rest = append(rest, &parser.ExpressionStatement{Token: tok, Expression: &parser.AssignmentExpression{Token: tok, Operator: "=", Left: d.Name, Value: d.Value}})
			}
		}
	}
	out := make([]parser.Statement, 0, len(stmts)+len(hoisted))
	out = append(out, stmts[:first]...)
	out = append(out, hoisted...)
	out = append(out, stmts[first])
	return append(out, rest...)
}

// simpleDeclarators reports whether every declarator binds a plain name.
func simpleDeclarators(decls []*parser.VarDeclarator) bool {
	for _, d := range decls {
		if d == nil || d.Name == nil || d.Name.Value == "" || d.Name.Value[0] == '<' {
			return false
		}
	}
	return true
}

// lowerUsingInForInitializer handles `for (using d = e; cond; upd) body`, where
// the resource lives for the whole loop. The binding moves ahead of the loop
// and the loop becomes the body of a try/finally, all inside a fresh block so
// the binding stays scoped to the statement. Returns nil if the loop head holds
// no `using` declaration.
func lowerUsingInForInitializer(forStmt *parser.ForStatement) parser.Statement {
	ls, ok := forStmt.Initializer.(*parser.LetStatement)
	if !ok || !ls.IsUsing {
		return nil
	}
	forStmt.Initializer = nil
	return &parser.BlockStatement{
		Token:      ls.Token,
		Statements: buildUsingScope(ls, 0, []parser.Statement{forStmt}),
	}
}

// buildUsingScope emits the binding for declarator idx followed by a
// try/finally guarding everything that comes after it. Declarators past idx are
// nested inside that try, which gives reverse-order disposal and keeps earlier
// resources protected if a later acquisition throws.
func buildUsingScope(ls *parser.LetStatement, idx int, rest []parser.Statement) []parser.Statement {
	if idx >= len(ls.Declarations) {
		return rest
	}
	d := ls.Declarations[idx]
	if d == nil || d.Name == nil {
		return buildUsingScope(ls, idx+1, rest)
	}

	binding := &parser.LetStatement{
		Token:          ls.Token,
		Declarations:   []*parser.VarDeclarator{d},
		Name:           d.Name,
		TypeAnnotation: d.TypeAnnotation,
		Value:          d.Value,
		ComputedType:   d.ComputedType,
	}

	// Per spec the dispose method is looked up when the declaration is
	// evaluated, not when disposal runs, so a non-disposable resource must
	// throw right here.
	guard := buildDisposableGuard(ls, d.Name)

	guarded := &parser.TryStatement{
		Token: ls.Token,
		Body: &parser.BlockStatement{
			Token:      ls.Token,
			Statements: buildUsingScope(ls, idx+1, rest),
		},
		FinallyBlock: &parser.BlockStatement{
			Token:      ls.Token,
			Statements: []parser.Statement{buildDisposeStatement(ls, d.Name)},
		},
	}

	return []parser.Statement{binding, guard, guarded}
}

// buildDisposableGuard produces
//
//	if (name !== null && name !== undefined && typeof name[Symbol.dispose] !== "function") {
//	    throw new TypeError("...");
//	}
//
// For `await using`, the resource qualifies if it has either
// `Symbol.asyncDispose` or `Symbol.dispose`.
func buildDisposableGuard(ls *parser.LetStatement, name *parser.Identifier) parser.Statement {
	tok := ls.Token

	missing := notCallableMethod(tok, name, "dispose")
	if ls.IsAwaitUsing {
		missing = &parser.InfixExpression{
			Token:    tok,
			Left:     notCallableMethod(tok, name, "asyncDispose"),
			Operator: "&&",
			Right:    missing,
		}
	}

	message := "Object is not disposable."
	if ls.IsAwaitUsing {
		message = "Object is not async disposable."
	}

	return &parser.IfStatement{
		Token: tok,
		Condition: &parser.InfixExpression{
			Token:    tok,
			Left:     buildPresenceCheck(tok, name),
			Operator: "&&",
			Right:    missing,
		},
		Consequence: &parser.BlockStatement{
			Token: tok,
			Statements: []parser.Statement{
				&parser.ThrowStatement{
					Token: tok,
					Value: &parser.NewExpression{
						Token:       tok,
						Constructor: synthIdentifier(tok, "TypeError"),
						Arguments:   []parser.Expression{&parser.StringLiteral{Token: tok, Value: message}},
					},
				},
			},
		},
	}
}

// notCallableMethod builds `typeof name[Symbol.<method>] !== "function"`.
func notCallableMethod(tok *lexer.Token, name *parser.Identifier, method string) parser.Expression {
	return &parser.InfixExpression{
		Token: tok,
		Left: &parser.TypeofExpression{
			Token:   tok,
			Operand: buildSymbolMethodAccess(tok, name, method),
		},
		Operator: "!==",
		Right:    &parser.StringLiteral{Token: tok, Value: "function"},
	}
}

// buildSymbolMethodAccess builds `name[Symbol.<method>]`.
func buildSymbolMethodAccess(tok *lexer.Token, name *parser.Identifier, method string) parser.Expression {
	return &parser.IndexExpression{
		Token: tok,
		Left:  synthIdentifier(tok, name.Value),
		Index: &parser.MemberExpression{
			Token:    tok,
			Object:   synthIdentifier(tok, "Symbol"),
			Property: synthIdentifier(tok, method),
		},
	}
}

// buildPresenceCheck builds `name !== null && name !== undefined`.
func buildPresenceCheck(tok *lexer.Token, name *parser.Identifier) parser.Expression {
	return &parser.InfixExpression{
		Token:    tok,
		Operator: "&&",
		Left: &parser.InfixExpression{
			Token:    tok,
			Left:     synthIdentifier(tok, name.Value),
			Operator: "!==",
			Right:    &parser.NullLiteral{Token: tok},
		},
		Right: &parser.InfixExpression{
			Token:    tok,
			Left:     synthIdentifier(tok, name.Value),
			Operator: "!==",
			Right:    &parser.UndefinedLiteral{Token: tok},
		},
	}
}

// buildDisposeStatement produces
//
//	if (name !== null && name !== undefined) { name[Symbol.dispose](); }
//
// For `await using` the call is awaited and prefers `Symbol.asyncDispose`,
// falling back to `Symbol.dispose`. Null and undefined resources are legal and
// dispose to nothing, per spec.
func buildDisposeStatement(ls *parser.LetStatement, name *parser.Identifier) parser.Statement {
	tok := ls.Token

	var call parser.Expression = disposeCall(tok, name, "dispose")
	if ls.IsAwaitUsing {
		call = &parser.AwaitExpression{
			Token: tok,
			Argument: &parser.TernaryExpression{
				Token:       tok,
				Condition:   notCallableMethod(tok, name, "asyncDispose"),
				Consequence: disposeCall(tok, name, "dispose"),
				Alternative: disposeCall(tok, name, "asyncDispose"),
			},
		}
	}

	return &parser.IfStatement{
		Token:     tok,
		Condition: buildPresenceCheck(tok, name),
		Consequence: &parser.BlockStatement{
			Token:      tok,
			Statements: []parser.Statement{&parser.ExpressionStatement{Token: tok, Expression: call}},
		},
	}
}

// disposeCall builds `name[Symbol.<method>]()`.
func disposeCall(tok *lexer.Token, name *parser.Identifier, method string) parser.Expression {
	return &parser.CallExpression{
		Token:    tok,
		Function: buildSymbolMethodAccess(tok, name, method),
	}
}

func synthIdentifier(tok *lexer.Token, name string) *parser.Identifier {
	return &parser.Identifier{Token: tok, Value: name}
}
