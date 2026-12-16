package parser

import (
	"reflect"

	"github.com/nooga/paserati/pkg/lexer"
)

// TypeScript-only syntax in a JavaScript file. tsc parses a .js file with the
// full TypeScript grammar and then reports each TypeScript-only construct
// (getJSSyntacticDiagnosticsForFile): a type annotation, an `enum`, a
// `namespace`, `import =`, a modifier like `private`, ... These are syntactic
// diagnostics that do not stop the file from being checked.
//
// Types that came from JSDoc are part of this tree too (they are applied as
// annotations); they are told apart by their position, which lies inside a
// doc comment or is unknown (line 0) for synthesized nodes.

type jsSyntaxWalker struct {
	p       *Parser
	docs    [][2]int
	visited map[uintptr]bool
}

func (p *Parser) reportJSOnlySyntax(program *Program) {
	if program == nil {
		return
	}
	w := &jsSyntaxWalker{p: p, docs: p.l.DocRanges(), visited: map[uintptr]bool{}}
	for _, st := range program.Statements {
		w.walk(st)
	}
}

var tokenPtrType = reflect.TypeOf((*lexer.Token)(nil))

// nodeToken returns the node's own `Token` field, if it has one.
func nodeToken(n Node) *lexer.Token {
	if n == nil {
		return nil
	}
	v := reflect.ValueOf(n)
	if v.Kind() != reflect.Ptr || v.IsNil() {
		return nil
	}
	v = v.Elem()
	if v.Kind() != reflect.Struct {
		return nil
	}
	f := v.FieldByName("Token")
	if !f.IsValid() || f.Type() != tokenPtrType || f.IsNil() {
		return nil
	}
	return f.Interface().(*lexer.Token)
}

// written reports whether n was written in the source (not synthesized or
// read from a JSDoc comment).
func (w *jsSyntaxWalker) written(n Node) bool {
	tok := nodeToken(n)
	if tok == nil || tok.Line == 0 {
		return false
	}
	for _, r := range w.docs {
		if tok.StartPos >= r[0] && tok.StartPos < r[1] {
			return false
		}
	}
	return true
}

func (w *jsSyntaxWalker) report(n Node, code, msg string) {
	tok := nodeToken(n)
	if tok == nil {
		return
	}
	w.p.addSemanticErrorWithCode(tok, code, msg)
}

func (w *jsSyntaxWalker) reportAt(tok *lexer.Token, code, msg string) {
	if tok == nil || tok.Line == 0 {
		return
	}
	w.p.addSemanticErrorWithCode(tok, code, msg)
}

func (w *jsSyntaxWalker) typeAnnotation(t Expression) {
	if t != nil && !isNilInterface(t) && w.written(t) {
		w.report(t, "TS8010", "Type annotations can only be used in TypeScript files.")
	}
}

func (w *jsSyntaxWalker) typeParams(tps []*TypeParameter) {
	if len(tps) > 0 && w.written(tps[0]) {
		w.report(tps[0], "TS8004", "Type parameter declarations can only be used in TypeScript files.")
	}
}

func (w *jsSyntaxWalker) typeArgs(args []Expression) {
	if len(args) > 0 && w.written(args[0]) {
		w.report(args[0], "TS8011", "Type arguments can only be used in TypeScript files.")
	}
}

func (w *jsSyntaxWalker) modifier(tok *lexer.Token, name string) {
	w.reportAt(tok, "TS8009", "The '"+name+"' modifier can only be used in TypeScript files.")
}

func (w *jsSyntaxWalker) declKind(n Node, kind string) {
	if w.written(n) {
		w.report(n, "TS8006", "'"+kind+"' declarations can only be used in TypeScript files.")
	}
}

func isNilInterface(n Node) bool {
	if n == nil {
		return true
	}
	v := reflect.ValueOf(n)
	return v.Kind() == reflect.Ptr && v.IsNil()
}

func (w *jsSyntaxWalker) params(ps []*Parameter) {
	for _, prm := range ps {
		if prm == nil {
			continue
		}
		if prm.IsPublic || prm.IsPrivate || prm.IsProtected || prm.IsReadonly {
			w.reportAt(prm.Token, "TS8012", "Parameter modifiers can only be used in TypeScript files.")
		}
		jsdocTyped := prm.TypeAnnotation != nil && !isNilInterface(prm.TypeAnnotation) && !w.written(prm.TypeAnnotation)
		if prm.Optional && !jsdocTyped && !prm.IsThis && prm.DefaultValue == nil && !prm.OptionalPattern {
			w.reportAt(prm.Token, "TS8009", "The '?' modifier can only be used in TypeScript files.")
		} else {
			w.typeAnnotation(prm.TypeAnnotation)
		}
		w.walk(prm.Pattern)
		w.walk(prm.DefaultValue)
	}
}

func (w *jsSyntaxWalker) function(tps []*TypeParameter, ps []*Parameter, rest *RestParameter, ret Expression, body Node) {
	w.typeParams(tps)
	w.params(ps)
	if rest != nil {
		w.typeAnnotation(rest.TypeAnnotation)
		w.walk(rest.Pattern)
	}
	w.typeAnnotation(ret)
	w.walk(body)
}

// walk visits n, reporting the TypeScript-only syntax it is; like tsc, it
// does not descend into a construct it reported.
func (w *jsSyntaxWalker) walk(n Node) {
	if isNilInterface(n) {
		return
	}
	ptr := reflect.ValueOf(n).Pointer()
	if w.visited[ptr] {
		return
	}
	w.visited[ptr] = true
	switch x := n.(type) {
	case *EnumDeclaration:
		w.declKind(x, "enum")
		return
	case *InterfaceDeclaration:
		w.declKind(x, "interface")
		return
	case *NamespaceDeclaration:
		kind := "namespace"
		if x.Token != nil && x.Token.Literal == "module" {
			kind = "module"
		}
		w.declKind(x, kind)
		return
	case *TypeAliasStatement:
		if w.written(x) {
			w.report(x, "TS8008", "Type aliases can only be used in TypeScript files.")
		}
		return
	case *ImportEqualsDeclaration:
		if w.written(x) {
			w.report(x, "TS8002", "'import ... =' can only be used in TypeScript files.")
		}
		return
	case *ExportAssignment:
		if w.written(x) {
			w.report(x, "TS8003", "'export =' can only be used in TypeScript files.")
		}
		return
	case *FunctionSignature:
		if w.written(x) && !x.HasBody {
			w.report(x, "TS8017", "Signature declarations can only be used in TypeScript files.")
		}
		return
	case *ImportDeclaration:
		if !w.written(x) {
			return
		}
		if x.IsTypeOnly {
			w.declKind(x, "import type")
			return
		}
		for _, s := range x.Specifiers {
			if ns, ok := s.(*ImportNamedSpecifier); ok && ns != nil && ns.IsTypeOnly {
				w.reportAt(ns.Token, "TS8006", "'import...type' declarations can only be used in TypeScript files.")
			}
		}
		return
	case *ExportNamedDeclaration:
		if w.written(x) && x.IsTypeOnly {
			w.declKind(x, "export type")
			return
		}
		for _, s := range x.Specifiers {
			if es, ok := s.(*ExportNamedSpecifier); ok && es != nil && es.IsTypeOnly && w.written(x) {
				w.reportAt(es.Token, "TS8006", "'export...type' declarations can only be used in TypeScript files.")
			}
		}
		w.walk(x.Declaration)
		return
	case *ExportAllDeclaration:
		if w.written(x) && x.IsTypeOnly {
			w.declKind(x, "export type")
		}
		return
	case *TypeAssertionExpression:
		if w.written(x) && x.TargetType != nil && w.written(x.TargetType) {
			w.report(x.TargetType, "TS8016", "Type assertion expressions can only be used in TypeScript files.")
			return
		}
	case *SatisfiesExpression:
		if w.written(x) && x.TargetType != nil && w.written(x.TargetType) {
			w.report(x.TargetType, "TS8037", "Type satisfaction expressions can only be used in TypeScript files.")
			return
		}
	case *NonNullExpression:
		if w.written(x) {
			w.report(x, "TS8013", "Non-null assertions can only be used in TypeScript files.")
			return
		}
	case *FunctionLiteral:
		w.function(x.TypeParameters, x.Parameters, x.RestParameter, x.ReturnTypeAnnotation, x.Body)
		return
	case *ArrowFunctionLiteral:
		w.function(x.TypeParameters, x.Parameters, x.RestParameter, x.ReturnTypeAnnotation, x.Body)
		return
	case *CallExpression:
		w.typeArgs(x.TypeArguments)
		w.walk(x.Function)
		for _, a := range x.Arguments {
			w.walk(a)
		}
		return
	case *NewExpression:
		w.typeArgs(x.TypeArguments)
		w.walk(x.Constructor)
		for _, a := range x.Arguments {
			w.walk(a)
		}
		return
	case *ClassDeclaration:
		w.class(x.TypeParameters, x.SuperClass, x.SuperTypeArgs, x.Implements, x.Body)
		return
	case *ClassExpression:
		w.class(x.TypeParameters, x.SuperClass, x.SuperTypeArgs, x.Implements, x.Body)
		return
	case *PropertyDefinition:
		if x.FromThisAssignment {
			return // declared by `this.x = ...` in a JS class body
		}
		w.memberModifiers(x.Token, x.IsPublic, x.IsPrivate, x.IsProtected, x.Readonly, x.IsDeclare, x.IsAbstract, x.IsOverride)
		if x.Optional && (x.TypeAnnotation == nil || w.written(x.TypeAnnotation)) {
			w.reportAt(x.Token, "TS8009", "The '?' modifier can only be used in TypeScript files.")
		} else {
			w.typeAnnotation(x.TypeAnnotation)
		}
		w.walk(x.Key)
		w.walk(x.Value)
		return
	case *MethodDefinition:
		w.memberModifiers(x.Token, x.IsPublic, x.IsPrivate, x.IsProtected, false, false, x.IsAbstract, x.IsOverride)
		w.walk(x.Key)
		w.walk(x.Value)
		return
	}
	w.children(reflect.ValueOf(n))
}

// memberModifiers reports the TypeScript-only modifiers of a class member.
func (w *jsSyntaxWalker) memberModifiers(tok *lexer.Token, pub, priv, prot, ro, decl, abs, ovr bool) {
	for _, m := range []struct {
		on   bool
		name string
	}{{pub, "public"}, {priv, "private"}, {prot, "protected"}, {ro, "readonly"}, {decl, "declare"}, {abs, "abstract"}, {ovr, "override"}} {
		if m.on && tok != nil && w.modifierWritten(tok.StartPos, m.name) {
			w.modifier(tok, m.name)
		}
	}
}

func (w *jsSyntaxWalker) class(tps []*TypeParameter, super Expression, superArgs []Expression, impls []*Identifier, body *ClassBody) {
	w.typeParams(tps)
	if g, ok := super.(*GenericTypeRef); ok && g != nil {
		w.typeArgs(g.TypeArguments)
	} else {
		w.walk(super)
	}
	w.typeArgs(superArgs)
	if len(impls) > 0 && impls[0] != nil && impls[0].Token != nil && impls[0].Token.Line > 0 {
		w.reportAt(impls[0].Token, "TS8005", "'implements' clauses can only be used in TypeScript files.")
	}
	if body != nil {
		w.walk(body)
	}
}

var (
	nodeIface     = reflect.TypeOf((*Node)(nil)).Elem()
	parserPkgPath = reflect.TypeOf(Program{}).PkgPath()
)

// children walks every Node reachable from v's fields.
func (w *jsSyntaxWalker) children(v reflect.Value) {
	for v.Kind() == reflect.Ptr || v.Kind() == reflect.Interface {
		if v.IsNil() {
			return
		}
		v = v.Elem()
	}
	if v.Kind() != reflect.Struct {
		return
	}
	for i := 0; i < v.NumField(); i++ {
		f := v.Field(i)
		if !v.Type().Field(i).IsExported() {
			continue
		}
		w.value(f)
	}
}

func (w *jsSyntaxWalker) value(f reflect.Value) {
	switch f.Kind() {
	case reflect.Interface, reflect.Ptr:
		if f.IsNil() {
			return
		}
		if f.Type().Implements(nodeIface) || f.Kind() == reflect.Interface && f.Elem().Type().Implements(nodeIface) {
			if n, ok := f.Interface().(Node); ok {
				w.walk(n)
			}
			return
		}
		// a parser struct that is not a Node itself (ObjectProperty, ...)
		if f.Kind() == reflect.Ptr && f.Type().Elem().PkgPath() == parserPkgPath && f.Type() != tokenPtrType {
			ptr := f.Pointer()
			if !w.visited[ptr] {
				w.visited[ptr] = true
				switch x := f.Interface().(type) {
				case *VarDeclarator:
					w.typeAnnotation(x.TypeAnnotation)
					w.walk(x.Value)
				case *ClassIndexSignature:
					w.typeAnnotation(x.KeyType)
				default:
					w.children(f)
				}
			}
		}
	case reflect.Slice:
		for j := 0; j < f.Len(); j++ {
			w.value(f.Index(j))
		}
	}
}

// modifierWritten reports whether the modifier keyword is written among the
// words directly before the member name at pos (JS class members synthesized
// from `this.x = ...` and #private names carry access flags no one wrote).
func (w *jsSyntaxWalker) modifierWritten(pos int, name string) bool {
	src := w.p.l.Input()
	i := pos
	for n := 0; n < 6 && i > 0; n++ {
		for i > 0 && (src[i-1] == ' ' || src[i-1] == '\t' || src[i-1] == '\n' || src[i-1] == '\r') {
			i--
		}
		j := i
		for j > 0 && isIdentByte(src[j-1]) {
			j--
		}
		if j == i {
			return false
		}
		if src[j:i] == name {
			return true
		}
		i = j
	}
	return false
}
