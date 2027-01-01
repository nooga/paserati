package checker

import (
	"regexp"
	"strings"

	"github.com/nooga/paserati/pkg/lexer"
	"github.com/nooga/paserati/pkg/parser"
)

// The names a file declares and never uses (--noUnusedLocals and
// --noUnusedParameters). tsc marks a symbol referenced while it resolves names
// and reports the others when a file is checked. Here one walk over the checked
// tree declares and resolves the names as its binder and resolveName do; the
// types matter only for the private members (unused_members.go).

// SetNoUnusedLocals mirrors --noUnusedLocals (TS6133, TS6138, TS6192, TS6196,
// TS6198, TS6199).
func (c *Checker) SetNoUnusedLocals(enabled bool) { c.noUnusedLocals = enabled }

// SetNoUnusedParameters mirrors --noUnusedParameters (TS6133, TS6198, TS6205).
func (c *Checker) SetNoUnusedParameters(enabled bool) { c.noUnusedParameters = enabled }

// nameMeaning is what a name stands for, or is looked up as.
type nameMeaning uint8

const (
	valueMeaning nameMeaning = 1 << iota
	typeMeaning
	namespaceMeaning
	anyMeaning = valueMeaning | typeMeaning | namespaceMeaning
)

// usedName is a declared name and how it was used (tsc's Symbol with its
// isReferenced).
type usedName struct {
	name     string
	meanings nameMeaning
	uses     nameMeaning
	// alias is an import, which may stand for anything.
	alias bool
	// exported names may be used by other files.
	exported bool
	// typeParameter is a function's own type parameter.
	typeParameter bool
	// inBody marks a variable or type a function's body declares, which its
	// parameters do not see.
	inBody bool
	decls  []*nameDecl
	// containers are the declarations that can have type parameters, which
	// they share (typeParams).
	containers []containerDecl
	typeParams nameTable
	// members are an enum's members or a namespace's exports, which every
	// declaration of it sees.
	members nameTable
	// shared is a global of a program with several files, whose type
	// parameters a declaration in another file may use.
	// FIXME: tsc reports the last of all the files' declarations.
	shared bool
	// classBody is where the body of the class it names begins.
	classBody int
}

// containerDecl is one declaration of a name that can have type parameters.
type containerDecl struct {
	node parser.Node
	// function declarations are bound before all others.
	function bool
	pos      int
}

func (n *usedName) addContainer(node parser.Node, function bool, pos int) {
	n.containers = append(n.containers, containerDecl{node, function, pos})
}

// lastContainer is the declaration tsc reports the type parameters of.
func (n *usedName) lastContainer() parser.Node {
	var last *containerDecl
	for i := range n.containers {
		d := &n.containers[i]
		if last == nil || last.function && !d.function || last.function == d.function && d.pos >= last.pos {
			last = d
		}
	}
	if last == nil {
		return nil
	}
	return last.node
}

// nameTable has the names of one scope, in the order they were declared.
type nameTable struct {
	byName map[string]*usedName
	order  []*usedName
}

func (t *nameTable) get(name string) *usedName {
	if s := t.byName[name]; s != nil {
		return s
	}
	s := &usedName{name: name}
	if t.byName == nil {
		t.byName = map[string]*usedName{}
	}
	t.byName[name] = s
	t.order = append(t.order, s)
	return s
}

// nameScope is a place names are looked up in.
type nameScope struct {
	parent *nameScope
	names  *nameTable
	// outer, when set, is searched after names: a namespace's exports.
	outer *nameTable
	// self is the name of the declaration this is the inside of: mentioning
	// it there does not use it.
	self *usedName
	// inParameters is set while the parameters of a function are visited.
	inParameters bool
}

// unusedWalk is the state of one file's walk.
type unusedWalk struct {
	c     *Checker
	scope *nameScope
	// ambient is set inside a `declare` declaration.
	ambient bool
	// inferred collects the names `infer` declares in the extends clause of
	// the conditional type being visited.
	inferred *nameTable
	lists    map[*lexer.Token]*variableList
	members  memberUses
	// checks report what is unused once everything was visited.
	checks []func()
}

// checkUnusedNames reports the names of program that nothing uses.
func (c *Checker) checkUnusedNames(program *parser.Program) {
	if !c.noUnusedLocals && !c.noUnusedParameters || c.inDeclarationFile() || program.HasParseDiagnostics {
		return
	}
	w := &unusedWalk{c: c, lists: map[*lexer.Token]*variableList{}}
	names := &nameTable{}
	isModule := isExternalModuleProgram(program) || c.jsSource && isCommonJSModuleProgram(program) || program.UsesImportMeta
	w.within(&nameScope{names: names}, func() {
		w.declareAll(program.Statements, names, false)
		w.hoistVars(program.Statements, names)
		if !isModule && c.sharedGlobals != nil && c.sharedGlobals.SeveralFiles {
			for _, name := range names.order {
				name.shared = true
			}
		}
		w.statements(program.Statements)
		w.documentationLinks()
	})
	if isModule {
		w.checkNames(names)
	}
	for _, check := range w.checks {
		check()
	}
}

func (w *unusedWalk) within(s *nameScope, visit func()) {
	s.parent = w.scope
	w.scope = s
	visit()
	w.scope = s.parent
}

// use looks name up and, unless it is only written there, marks it used.
func (w *unusedWalk) use(name string, as nameMeaning, read bool) *usedName {
	var self *usedName
	for s := w.scope; s != nil; s = s.parent {
		for _, table := range [...]*nameTable{s.names, s.outer} {
			if table == nil {
				continue
			}
			found := table.byName[name]
			if found == nil || found.meanings&as == 0 && !found.alias || s.inParameters && found.inBody {
				continue
			}
			if read && found != self {
				found.uses |= as
			}
			return found
		}
		if s.self != nil {
			self = s.self
		}
	}
	return nil
}

var (
	docComment = regexp.MustCompile(`(?s)/\*\*.*?\*/`)
	docLink    = regexp.MustCompile(`\{@link(?:code|plain)?\s+([\p{L}\p{N}_$]+)`)
)

// documentationLinks uses the names that `{@link Name}` in a doc comment
// mentions. FIXME: it finds those of the file's own scope only.
func (w *unusedWalk) documentationLinks() {
	if w.c.source == nil || !strings.Contains(w.c.source.Content, "{@link") {
		return
	}
	for _, comment := range docComment.FindAllString(w.c.source.Content, -1) {
		for _, link := range docLink.FindAllStringSubmatch(comment, -1) {
			w.use(link[1], anyMeaning, true)
		}
	}
}

var (
	docType  = regexp.MustCompile(`@\w+\s*\{[^}]*\}`)
	nameWord = regexp.MustCompile(`[\p{L}_$][\p{L}\p{N}_$]*`)
)

// classDocTypes uses the names in the types of the doc comments in a
// JavaScript class: the parser does not keep them all (`/** @type {T} */
// this.p;` declares a property).
func (w *unusedWalk) classDocTypes(body *parser.ClassBody) {
	if !w.c.jsSource || w.c.source == nil || body.Token == nil || body.EndPos > len(w.c.source.Content) || body.Token.StartPos > body.EndPos {
		return
	}
	for _, comment := range docComment.FindAllString(w.c.source.Content[body.Token.StartPos:body.EndPos], -1) {
		for _, typ := range docType.FindAllString(comment, -1) {
			for _, name := range nameWord.FindAllString(typ[strings.IndexByte(typ, '{'):], -1) {
				w.use(name, typeMeaning, true)
			}
		}
	}
}

// --- Declarations -------------------------------------------------------------

// functionDeclaration is the function a statement declares: one of the two is
// set, the signature for an overload or an ambient function.
func functionDeclaration(s parser.Statement) (*parser.FunctionLiteral, *parser.FunctionSignature) {
	es, ok := s.(*parser.ExpressionStatement)
	if !ok || es == nil {
		return nil, nil
	}
	switch fn := es.Expression.(type) {
	case *parser.FunctionLiteral:
		if fn != nil && fn.Name != nil && !fn.Parenthesized {
			return fn, nil
		}
	case *parser.FunctionSignature:
		if fn != nil && fn.Name != nil {
			return nil, fn
		}
	}
	return nil, nil
}

func (w *unusedWalk) declareAll(stmts []parser.Statement, in *nameTable, body bool) {
	for _, s := range stmts {
		w.declare(s, in, false, body)
	}
}

// declared adds a declaration of id to in.
func (w *unusedWalk) declared(in *nameTable, id *parser.Identifier, as nameMeaning, exported, body bool, d *nameDecl) *usedName {
	s := in.get(id.Value)
	if body && s.meanings == 0 && !s.typeParameter {
		s.inBody = true
	}
	s.meanings |= as
	s.exported = s.exported || exported
	d.name = id
	d.ambient = d.ambient || w.ambient
	s.decls = append(s.decls, d)
	return s
}

// declare adds what statement s declares in its own block to in; `var` is
// hoisted (see hoistVars). body says that in is the scope of a function whose
// body has s.
func (w *unusedWalk) declare(s parser.Statement, in *nameTable, exported, body bool) {
	if fn, sig := functionDeclaration(s); fn != nil {
		name := w.declared(in, fn.Name, valueMeaning, exported, false, &nameDecl{})
		name.addContainer(fn, true, tokenPos(fn.Name.Token))
		return
	} else if sig != nil {
		name := w.declared(in, sig.Name, valueMeaning, exported, false, &nameDecl{ambient: sig.Declare})
		name.addContainer(sig, true, tokenPos(sig.Name.Token))
		return
	}
	switch n := s.(type) {
	case *parser.LetStatement, *parser.ConstStatement, *parser.ArrayDestructuringDeclaration, *parser.ObjectDestructuringDeclaration, *parser.DeclarationGroup:
		w.declareVariables(n, in, exported, body, false)
	case *parser.LabeledStatement:
		w.declare(n.Statement, in, false, body)
	case *parser.ExportNamedDeclaration:
		if n.Declaration != nil {
			w.declare(n.Declaration, in, true, body)
		}
	case *parser.ExportDefaultDeclaration:
		switch d := n.Declaration.(type) {
		case *parser.FunctionLiteral:
			if d.Name != nil && !d.Parenthesized {
				w.declared(in, d.Name, valueMeaning, true, false, &nameDecl{}).addContainer(d, true, tokenPos(d.Name.Token))
			}
		case *parser.ClassExpression:
			if d.Name != nil {
				w.declared(in, d.Name, valueMeaning|typeMeaning, true, false, &nameDecl{}).addContainer(d, false, tokenPos(d.Name.Token))
			}
		}
	case *parser.ClassDeclaration:
		if n.Name != nil {
			name := w.declared(in, n.Name, valueMeaning|typeMeaning, exported, body, &nameDecl{isType: true, ambient: n.Declare})
			name.addContainer(n, false, tokenPos(n.Name.Token))
		}
	case *parser.InterfaceDeclaration:
		if n.Name != nil {
			name := w.declared(in, n.Name, typeMeaning, exported, body, &nameDecl{isType: true})
			name.addContainer(n, false, tokenPos(n.Name.Token))
		}
	case *parser.TypeAliasStatement:
		if n.Name != nil {
			name := w.declared(in, n.Name, typeMeaning, exported, body, &nameDecl{isType: true})
			name.addContainer(n, false, tokenPos(n.Name.Token))
		}
	case *parser.NamespaceDeclaration:
		if n.Name == nil || n.AmbientModule || n.Name.Value == "global" && n.Declare {
			return
		}
		name := w.declared(in, n.Name, valueMeaning|namespaceMeaning, exported || n.IsExported, false, &nameDecl{ambient: n.Declare})
		name.addContainer(n, false, tokenPos(n.Name.Token))
		if n.Body != nil {
			for _, inner := range n.Body.Statements {
				switch e := inner.(type) {
				case *parser.ExportNamedDeclaration:
					if e.Declaration != nil {
						w.exportedNames(e.Declaration, &name.members)
					}
				case *parser.NamespaceDeclaration:
					if e.IsExported {
						w.exportedNames(e, &name.members)
					}
				}
			}
		}
	case *parser.ExpressionStatement:
		if e, ok := n.Expression.(*parser.EnumDeclaration); ok && e != nil && e.Name != nil {
			name := w.declared(in, e.Name, anyMeaning, exported, body, &nameDecl{isType: true, ambient: e.Declare})
			name.addContainer(e, false, tokenPos(e.Name.Token))
			for _, m := range e.Members {
				if m != nil && m.Name != nil {
					name.members.get(m.Name.Value).meanings |= anyMeaning
				}
			}
		}
	case *parser.ImportDeclaration:
		w.declareImports(n, in, body)
	case *parser.ImportEqualsDeclaration:
		if n.Name != nil {
			w.declared(in, n.Name, 0, n.IsExported, false, &nameDecl{}).alias = true
		}
	}
}

// exportedNames adds the names statement s declares to a namespace's exports.
func (w *unusedWalk) exportedNames(s parser.Statement, in *nameTable) {
	own := &nameTable{}
	saved := w.lists
	w.lists = map[*lexer.Token]*variableList{}
	w.declare(s, own, true, false)
	w.hoistVars([]parser.Statement{s}, own)
	w.lists = saved
	for _, name := range own.order {
		to := in.get(name.name)
		to.meanings |= name.meanings
		to.alias = to.alias || name.alias
	}
}

func (w *unusedWalk) declareImports(n *parser.ImportDeclaration, in *nameTable, body bool) {
	clause := &importClause{node: n, size: len(n.Specifiers)}
	for _, spec := range n.Specifiers {
		var local *parser.Identifier
		switch sp := spec.(type) {
		case *parser.ImportDefaultSpecifier:
			local = sp.Local
		case *parser.ImportNamedSpecifier:
			local = sp.Local
		case *parser.ImportNamespaceSpecifier:
			local = sp.Local
		}
		if local != nil {
			w.declared(in, local, 0, false, body, &nameDecl{imported: clause, isType: n.IsTypeOnly}).alias = true
		}
	}
}

// hoistVars adds the `var`s in stmts and the blocks below them to in, the
// scope of the function (or file, or namespace) they are in.
func (w *unusedWalk) hoistVars(stmts []parser.Statement, in *nameTable) {
	block := func(b *parser.BlockStatement) {
		if b != nil {
			w.hoistVars(b.Statements, in)
		}
	}
	for _, s := range stmts {
		switch n := s.(type) {
		case *parser.VarStatement, *parser.ArrayDestructuringDeclaration, *parser.ObjectDestructuringDeclaration, *parser.DeclarationGroup:
			w.declareVariables(n, in, false, true, true)
		case *parser.ExportNamedDeclaration:
			if n.Declaration != nil {
				w.declareVariables(n.Declaration, in, true, true, true)
			}
		case *parser.BlockStatement:
			block(n)
		case *parser.IfStatement:
			block(n.Consequence)
			block(n.Alternative)
		case *parser.WhileStatement:
			block(n.Body)
		case *parser.DoWhileStatement:
			block(n.Body)
		case *parser.ForStatement:
			w.declareVariables(n.Initializer, in, false, true, true)
			block(n.Body)
		case *parser.ForInStatement:
			w.declareLoopVariables(n.Variable, in, true)
			block(n.Body)
		case *parser.ForOfStatement:
			w.declareLoopVariables(n.Variable, in, true)
			block(n.Body)
		case *parser.LabeledStatement:
			w.hoistVars([]parser.Statement{n.Statement}, in)
		case *parser.WithStatement:
			w.hoistVars([]parser.Statement{n.Body}, in)
		case *parser.TryStatement:
			block(n.Body)
			if n.CatchClause != nil {
				block(n.CatchClause.Body)
			}
			block(n.FinallyBlock)
		case *parser.SwitchStatement:
			for _, sc := range n.Cases {
				if sc != nil {
					block(sc.Body)
				}
			}
		}
	}
}

// declareLoopVariables declares the variables of a for-in or for-of head.
func (w *unusedWalk) declareLoopVariables(head parser.Statement, in *nameTable, isVar bool) {
	w.declareVariables(head, in, false, isVar, isVar)
	if list := w.lists[statementToken(head)]; list != nil {
		list.loop = true
	}
}

// statementToken is the token a variable declaration list starts with. The
// parser makes a statement of each pattern in a list and one of the variables
// between them, which share it.
func statementToken(s parser.Statement) *lexer.Token {
	switch n := s.(type) {
	case *parser.LetStatement:
		return n.Token
	case *parser.ConstStatement:
		return n.Token
	case *parser.VarStatement:
		return n.Token
	case *parser.ArrayDestructuringDeclaration:
		return n.Token
	case *parser.ObjectDestructuringDeclaration:
		return n.Token
	case *parser.DeclarationGroup:
		if len(n.Declarations) > 0 {
			return statementToken(n.Declarations[0])
		}
	}
	return nil
}

// declareVariables adds the variables of a declaration list to in: those of a
// `var` list when vars is set, of any other when it is not.
func (w *unusedWalk) declareVariables(s parser.Statement, in *nameTable, exported, body, vars bool) {
	token := statementToken(s)
	if token == nil || (token.Type == lexer.VAR) != vars {
		return
	}
	if group, ok := s.(*parser.DeclarationGroup); ok {
		for _, d := range group.Declarations {
			w.declareVariables(d, in, exported, body, vars)
		}
		return
	}
	list := w.lists[token]
	if list == nil {
		list = &variableList{token: token}
		w.lists[token] = list
	}
	variables := func(decls []*parser.VarDeclarator, declare, using bool) {
		list.size += len(decls)
		for _, d := range decls {
			if d != nil && d.Name != nil {
				w.declared(in, d.Name, valueMeaning, exported, body, &nameDecl{list: list, using: using, ambient: declare})
			}
		}
	}
	switch n := s.(type) {
	case *parser.LetStatement:
		variables(n.Declarations, n.Declare, n.IsUsing || n.IsAwaitUsing)
	case *parser.ConstStatement:
		variables(n.Declarations, n.Declare, false)
	case *parser.VarStatement:
		variables(n.Declarations, n.Declare, false)
	case *parser.ArrayDestructuringDeclaration:
		list.size++
		w.declarePattern(n, &bindingPattern{list: list}, in, exported, body)
	case *parser.ObjectDestructuringDeclaration:
		list.size++
		w.declarePattern(n, &bindingPattern{list: list}, in, exported, body)
	}
}

// patternPart is one element of a binding pattern.
type patternPart struct {
	target parser.Expression // nil for a hole
	start  parser.Node       // where the element begins
	// renamed is a property bound to another name (`{ a: b }`).
	renamed bool
	rest    bool
}

// patternParts lists the elements of a pattern in any of the forms the parser
// gives one; isPattern is false for anything else.
func patternParts(pattern parser.Node) (parts []patternPart, object, isPattern bool) {
	element := func(e *parser.DestructuringElement) {
		if e == nil || isNilNode(e.Target) {
			parts = append(parts, patternPart{})
			return
		}
		parts = append(parts, patternPart{target: e.Target, start: e.Target, rest: e.IsRest})
	}
	elements := func(es []*parser.DestructuringElement) {
		for _, e := range es {
			element(e)
		}
	}
	properties := func(ps []*parser.DestructuringProperty, rest *parser.DestructuringElement) {
		for _, p := range ps {
			if p != nil {
				parts = append(parts, patternPart{target: p.Target, start: p.Key, renamed: !sameToken(p.Key, p.Target)})
			}
		}
		if rest != nil {
			parts = append(parts, patternPart{target: rest.Target, start: rest.Target, rest: true})
		}
	}
	switch n := pattern.(type) {
	case *parser.ArrayDestructuringDeclaration:
		elements(n.Elements)
	case *parser.ArrayDestructuringAssignment:
		elements(n.Elements)
	case *parser.ArrayParameterPattern:
		elements(n.Elements)
	case *parser.ArrayLiteral:
		for i, e := range n.Elements {
			if spread, ok := e.(*parser.SpreadElement); ok {
				parts = append(parts, patternPart{target: spread.Argument, start: spread, rest: true})
			} else if isNilNode(e) || i < len(n.Elisions) && n.Elisions[i] {
				parts = append(parts, patternPart{})
			} else {
				parts = append(parts, patternPart{target: e, start: e})
			}
		}
	case *parser.ObjectDestructuringDeclaration:
		properties(n.Properties, n.RestProperty)
		object = true
	case *parser.ObjectDestructuringAssignment:
		properties(n.Properties, n.RestProperty)
		object = true
	case *parser.ObjectParameterPattern:
		properties(n.Properties, n.RestProperty)
		object = true
	case *parser.ObjectLiteral:
		object = true
		for _, p := range n.Properties {
			if p == nil {
				continue
			}
			if spread, ok := p.Key.(*parser.SpreadElement); ok {
				parts = append(parts, patternPart{target: spread.Argument, start: spread, rest: true})
				continue
			}
			parts = append(parts, patternPart{target: p.Value, start: p.Key, renamed: !sameToken(p.Key, withoutDefault(p.Value))})
		}
	default:
		return nil, false, false
	}
	return parts, object, true
}

// withoutDefault is the target of a nested `target = default`.
func withoutDefault(target parser.Expression) parser.Expression {
	if a, ok := target.(*parser.AssignmentExpression); ok && a.Operator == "=" {
		return a.Left
	}
	return target
}

func sameToken(a, b parser.Node) bool {
	x, xOK := a.(*parser.Identifier)
	y, yOK := b.(*parser.Identifier)
	return xOK && yOK && tokenPos(x.Token) == tokenPos(y.Token)
}

// declarePattern adds the variables of the pattern node to in. p says what it
// is the pattern of.
func (w *unusedWalk) declarePattern(node parser.Node, p *bindingPattern, in *nameTable, exported, body bool) {
	parts, object, ok := patternParts(node)
	if !ok {
		return
	}
	p.node, p.object, p.size = node, object, len(parts)
	p.rest = len(parts) > 0 && parts[len(parts)-1].rest
	for i, part := range parts {
		if part.target == nil {
			continue
		}
		target := withoutDefault(part.target)
		if id, ok := target.(*parser.Identifier); ok {
			w.declared(in, id, valueMeaning, exported, body, &nameDecl{list: p.list, pattern: p, part: part, last: i == len(parts)-1})
			continue
		}
		w.declarePattern(target, &bindingPattern{list: p.list, parameter: p.parameter, nested: true}, in, exported, body)
	}
}

// visitPattern visits the defaults and computed keys of a binding pattern.
func (w *unusedWalk) visitPattern(node parser.Node) {
	parts, _, ok := patternParts(node)
	if !ok {
		return
	}
	for _, part := range parts {
		if key, ok := part.start.(*parser.ComputedPropertyName); ok {
			w.visit(key.Expr)
		}
		if part.target == nil {
			continue
		}
		if a, ok := part.target.(*parser.AssignmentExpression); ok && a.Operator == "=" {
			w.visit(a.Value)
		}
		w.visitPattern(withoutDefault(part.target))
	}
	w.visitDefaults(node)
}

// visitDefaults visits the defaults a pattern keeps beside its targets.
func (w *unusedWalk) visitDefaults(node parser.Node) {
	elements := func(es []*parser.DestructuringElement) {
		for _, e := range es {
			if e != nil {
				w.visit(e.Default)
			}
		}
	}
	properties := func(ps []*parser.DestructuringProperty) {
		for _, p := range ps {
			if p != nil {
				w.visit(p.Default)
			}
		}
	}
	switch n := node.(type) {
	case *parser.ArrayDestructuringDeclaration:
		elements(n.Elements)
	case *parser.ArrayDestructuringAssignment:
		elements(n.Elements)
	case *parser.ArrayParameterPattern:
		elements(n.Elements)
	case *parser.ObjectDestructuringDeclaration:
		properties(n.Properties)
	case *parser.ObjectDestructuringAssignment:
		properties(n.Properties)
	case *parser.ObjectParameterPattern:
		properties(n.Properties)
	}
}

func tokenPos(t *lexer.Token) int {
	if t == nil {
		return -1
	}
	return t.StartPos
}
