package checker

import (
	"reflect"

	"github.com/nooga/paserati/pkg/parser"
)

// The walk of checkUnusedNames: it enters every scope, declares its names and
// uses the ones expressions and types mention.

func (w *unusedWalk) statements(stmts []parser.Statement) {
	for _, s := range stmts {
		w.visit(s)
	}
}

// block visits statements in a block scope of their own.
func (w *unusedWalk) block(stmts []parser.Statement) {
	names := &nameTable{}
	w.within(&nameScope{names: names}, func() {
		w.declareAll(stmts, names, false)
		w.statements(stmts)
	})
	w.checkNames(names)
}

// inAmbient visits what a `declare` covers.
func (w *unusedWalk) inAmbient(declare bool, visit func()) {
	saved := w.ambient
	w.ambient = w.ambient || declare
	visit()
	w.ambient = saved
}

// declaredName is the name a declaration in the current scope declares.
func (w *unusedWalk) declaredName(id *parser.Identifier) *usedName {
	if id == nil {
		return nil
	}
	return w.scope.names.byName[id.Value]
}

// children calls visit for the nodes directly below node.
func (w *unusedWalk) children(node parser.Node, visit func(parser.Node)) {
	walkNodeFields(reflect.ValueOf(node), func(child parser.Node) bool {
		visit(child)
		return false
	})
}

func (w *unusedWalk) visitAll(es []parser.Expression) {
	for _, e := range es {
		w.visit(e)
	}
}

func (w *unusedWalk) typesOf(es []parser.Expression) {
	for _, e := range es {
		w.visitType(e)
	}
}

// visit visits a statement, or an expression whose value is read.
func (w *unusedWalk) visit(node parser.Node) {
	if isNilNode(node) {
		return
	}
	if s, ok := node.(parser.Statement); ok && w.visitStatement(s) {
		return
	}
	switch n := node.(type) {
	case *parser.Identifier:
		w.use(n.Value, valueMeaning, true)
	case *parser.PrivateIdentifier:
		w.members.use(w.c.privateNameUse(n.Token, n.Value))
	case *parser.ComputedPropertyName:
		w.visit(n.Expr)
	case *parser.FunctionLiteral:
		w.functionLiteral(nil, n)
	case *parser.ArrowFunctionLiteral:
		f := functionParts{node: n, typeParams: n.TypeParameters, params: n.Parameters, rest: n.RestParameter, returns: n.ReturnTypeAnnotation, hasBody: true}
		if b, ok := n.Body.(*parser.BlockStatement); ok && b != nil {
			f.body = b.Statements
		} else {
			f.result = n.Body
		}
		f.raise(n.LoweredParams, n.LoweredStmts)
		w.function(f)
	case *parser.MethodDefinition: // in an object literal
		w.propertyName(n.Key)
		w.functionLiteral(nil, n.Value)
	case *parser.ShorthandMethod:
		f := functionParts{node: n, params: n.Parameters, rest: n.RestParameter, returns: n.ReturnTypeAnnotation, hasBody: n.Body != nil}
		if n.Body != nil {
			f.body = n.Body.Statements
		}
		w.function(f)
	case *parser.ClassExpression:
		w.class(nil, n, n.Name, n.TypeParameters, n.SuperClass, n.SuperTypeArgs, n.Implements, n.Decorators, n.Body)
	case *parser.ObjectLiteral:
		for _, p := range n.Properties {
			if p == nil {
				continue
			}
			w.propertyName(p.Key)
			w.visit(p.Value)
		}
	case *parser.MemberExpression:
		w.member(n.Object, n.Property, false)
	case *parser.OptionalChainingExpression:
		w.member(n.Object, n.Property, false)
		w.visit(n.Continuation)
	case *parser.IndexExpression:
		w.element(n.Left, n.Index, false)
	case *parser.OptionalIndexExpression:
		w.element(n.Object, n.Index, false)
		w.visit(n.Continuation)
	case *parser.AssignmentExpression:
		if n.Operator == "=" {
			w.write(n.Left)
		} else {
			w.visit(n.Left)
		}
		w.visit(n.Value)
		w.visitType(n.JSDocType)
	case *parser.ArrayDestructuringAssignment:
		w.write(n)
		w.visit(n.Value)
	case *parser.ObjectDestructuringAssignment:
		w.write(n)
		w.visit(n.Value)
	case *parser.CallExpression:
		w.visit(n.Function)
		w.typesOf(n.TypeArguments)
		w.visitAll(n.Arguments)
	case *parser.NewExpression:
		w.visit(n.Constructor)
		w.typesOf(n.TypeArguments)
		w.visitAll(n.Arguments)
	case *parser.OptionalCallExpression:
		w.visit(n.Function)
		w.typesOf(n.TypeArguments)
		w.visitAll(n.Arguments)
		w.visit(n.Continuation)
	case *parser.TaggedTemplateExpression:
		w.visit(n.Tag)
		w.typesOf(n.TypeArguments)
		w.visit(n.Template)
	case *parser.GenericTypeRef: // f<T>, and the base of a class
		if n.Qualifier != nil {
			w.visit(n.Qualifier)
		} else {
			w.visit(n.Name)
		}
		w.typesOf(n.TypeArguments)
	case *parser.TypeAssertionExpression:
		w.visit(n.Expression)
		if id, ok := n.TargetType.(*parser.Identifier); !ok || id.Value != "const" {
			w.visitType(n.TargetType)
		}
	case *parser.SatisfiesExpression:
		w.visit(n.Expression)
		w.visitType(n.TargetType)
	case *parser.JSXElement:
		w.jsx(n)
	case *parser.EnumDeclaration:
		w.enum(n)
	case *parser.FunctionSignature:
		w.signature(w.declaredName(n.Name), n.Declare, n)
	default:
		w.children(node, w.visit)
	}
}

// visitStatement visits the statements that declare or bind something, and
// reports whether s was one.
func (w *unusedWalk) visitStatement(s parser.Statement) bool {
	if fn, sig := functionDeclaration(s); fn != nil {
		w.functionLiteral(w.declaredName(fn.Name), fn)
		return true
	} else if sig != nil {
		w.signature(w.declaredName(sig.Name), sig.Declare, sig)
		return true
	}
	variables := func(decls []*parser.VarDeclarator, declare bool) {
		for _, d := range decls {
			if d != nil {
				w.visitType(d.TypeAnnotation)
				w.visit(d.Value)
			}
		}
	}
	switch n := s.(type) {
	case *parser.LetStatement:
		variables(n.Declarations, n.Declare)
	case *parser.ConstStatement:
		variables(n.Declarations, n.Declare)
	case *parser.VarStatement:
		variables(n.Declarations, n.Declare)
	case *parser.ArrayDestructuringDeclaration:
		w.visitPattern(n)
		w.visitType(n.TypeAnnotation)
		w.visit(n.Value)
	case *parser.ObjectDestructuringDeclaration:
		w.visitPattern(n)
		w.members.usePattern(w.c, n)
		w.visitType(n.TypeAnnotation)
		w.visit(n.Value)
	case *parser.BlockStatement:
		w.block(n.Statements)
	case *parser.ForStatement:
		w.loop(n.Initializer, func(names *nameTable) {
			w.declareVariables(n.Initializer, names, false, false, false)
			w.visit(n.Initializer)
			w.visit(n.Condition)
			w.visit(n.Update)
			w.visit(n.Body)
		})
	case *parser.ForInStatement:
		w.loop(n.Variable, func(names *nameTable) {
			w.loopHead(n.Variable, names)
			w.visit(n.Object)
			w.visit(n.Body)
		})
	case *parser.ForOfStatement:
		w.loop(n.Variable, func(names *nameTable) {
			w.loopHead(n.Variable, names)
			w.visit(n.Iterable)
			w.visit(n.Body)
		})
	case *parser.SwitchStatement:
		w.visit(n.Expression)
		names := &nameTable{}
		w.within(&nameScope{names: names}, func() {
			for _, sc := range n.Cases {
				if sc != nil && sc.Body != nil {
					w.declareAll(sc.Body.Statements, names, false)
				}
			}
			for _, sc := range n.Cases {
				if sc != nil {
					w.visit(sc.Condition)
					if sc.Body != nil {
						w.statements(sc.Body.Statements)
					}
				}
			}
		})
		w.checkNames(names)
	case *parser.TryStatement:
		w.visit(n.Body)
		if cc := n.CatchClause; cc != nil {
			// tsc does not report the variable of a catch clause.
			names := &nameTable{}
			if id, ok := cc.Parameter.(*parser.Identifier); ok {
				w.declared(names, id, valueMeaning, false, false, &nameDecl{})
			} else if !isNilNode(cc.Parameter) {
				w.declarePattern(cc.Parameter, &bindingPattern{}, names, false, false)
			}
			w.within(&nameScope{names: names}, func() {
				w.visitPattern(cc.Parameter)
				w.visitType(cc.TypeAnnotation)
				w.visit(cc.Body)
			})
		}
		w.visit(n.FinallyBlock)
	case *parser.LabeledStatement:
		w.visit(n.Statement)
	case *parser.BreakStatement, *parser.ContinueStatement, *parser.ImportDeclaration, *parser.ExportAllDeclaration,
		*parser.EmptyStatement, *parser.RunInitializersStatement:
	case *parser.ExportNamedDeclaration:
		if n.Declaration != nil {
			w.visit(n.Declaration)
		}
		if n.Source != nil {
			break
		}
		for _, spec := range n.Specifiers {
			if sp, ok := spec.(*parser.ExportNamedSpecifier); ok {
				if id, ok := sp.Local.(*parser.Identifier); ok {
					w.use(id.Value, anyMeaning, true)
				}
			}
		}
	case *parser.ExportDefaultDeclaration:
		switch d := n.Declaration.(type) {
		case *parser.FunctionLiteral:
			w.functionLiteral(w.declaredName(d.Name), d)
		case *parser.ClassExpression:
			w.class(w.declaredName(d.Name), d, nil, d.TypeParameters, d.SuperClass, d.SuperTypeArgs, d.Implements, d.Decorators, d.Body)
		default:
			w.exportedValue(d)
		}
	case *parser.ExportAssignment:
		w.exportedValue(n.Expression)
	case *parser.ImportEqualsDeclaration:
		if id, ok := n.Entity.(*parser.Identifier); ok {
			w.use(id.Value, anyMeaning, true)
		} else {
			w.namespace(n.Entity)
		}
	case *parser.ClassDeclaration:
		w.inAmbient(n.Declare, func() {
			w.class(w.declaredName(n.Name), n, nil, n.TypeParameters, n.SuperClass, n.SuperTypeArgs, n.Implements, n.Decorators, n.Body)
		})
	case *parser.InterfaceDeclaration:
		w.interfaceDeclaration(n)
	case *parser.TypeAliasStatement:
		of, names := w.declaredName(n.Name), &nameTable{}
		w.within(&nameScope{names: names, self: of}, func() {
			w.typeParameters(n.TypeParameters, names)
			w.visitType(n.Type)
		})
		w.checkTypeParameters(of, n, n.TypeParameters, names)
	case *parser.NamespaceDeclaration:
		if n.Body == nil {
			break
		}
		of, names := w.declaredName(n.Name), &nameTable{}
		scope := &nameScope{names: names, self: of}
		if of != nil {
			scope.outer = &of.members
		}
		w.inAmbient(n.Declare, func() {
			w.within(scope, func() {
				w.declareAll(n.Body.Statements, names, false)
				w.hoistVars(n.Body.Statements, names)
				w.statements(n.Body.Statements)
			})
			w.checkNames(names)
		})
	default:
		return false
	}
	return true
}

// exportedValue visits what `export default` or `export =` exports: a name
// there stands for all it means.
func (w *unusedWalk) exportedValue(e parser.Expression) {
	if id, ok := e.(*parser.Identifier); ok {
		w.use(id.Value, anyMeaning, true)
		return
	}
	w.visit(e)
}

// loop visits a loop whose head can declare variables of its own.
func (w *unusedWalk) loop(head parser.Statement, visit func(*nameTable)) {
	names := &nameTable{}
	w.within(&nameScope{names: names}, func() { visit(names) })
	w.checkNames(names)
}

func (w *unusedWalk) loopHead(head parser.Statement, names *nameTable) {
	if statementToken(head) != nil {
		w.declareLoopVariables(head, names, false)
		w.visit(head)
		return
	}
	if es, ok := head.(*parser.ExpressionStatement); ok && es != nil {
		w.write(es.Expression)
		return
	}
	w.visit(head)
}

// write visits the target of an assignment: naming a variable or a private
// member there does not read it.
func (w *unusedWalk) write(target parser.Node) {
	if isNilNode(target) {
		return
	}
	switch n := target.(type) {
	case *parser.Identifier:
	case *parser.MemberExpression:
		w.member(n.Object, n.Property, true)
	case *parser.IndexExpression:
		w.element(n.Left, n.Index, true)
	case *parser.AssignmentExpression: // a target with a default
		w.write(n.Left)
		w.visit(n.Value)
	default:
		parts, _, ok := patternParts(target)
		if !ok {
			w.visit(target)
			return
		}
		ofThis := false
		if n, ok := target.(*parser.ObjectDestructuringAssignment); ok {
			_, ofThis = n.Value.(*parser.ThisExpression)
		}
		for _, part := range parts {
			if part.start != nil {
				w.propertyName(part.start)
				w.members.useAt(w.c, part.start, ofThis)
			}
			switch {
			case part.target == nil:
			case part.rest:
				w.visit(part.target)
			default:
				w.write(part.target)
			}
		}
		w.visitDefaults(target)
	}
}

// propertyName visits the expression of a computed name; any other names
// nothing in scope.
func (w *unusedWalk) propertyName(key parser.Node) {
	switch k := key.(type) {
	case *parser.ComputedPropertyName:
		w.visit(k.Expr)
	case *parser.SpreadElement:
		w.visit(k.Argument)
	}
}

// --- Functions ------------------------------------------------------------------

// functionParts is a function of any form.
type functionParts struct {
	node       parser.Node
	of         *usedName // what it declares, if anything
	self       *usedName // what it declares a statement of
	typeParams []*parser.TypeParameter
	params     []*parser.Parameter
	rest       *parser.RestParameter
	returns    parser.Expression
	hasBody    bool
	body       []parser.Statement
	result     parser.Node // an arrow's expression
}

// raise undoes the lowering of destructured parameters into the body.
func (f *functionParts) raise(params []*parser.Parameter, stmts int) {
	if params != nil {
		f.params = params
		if stmts <= len(f.body) {
			f.body = f.body[stmts:]
		}
	}
}

func (w *unusedWalk) functionLiteral(declares *usedName, n *parser.FunctionLiteral) {
	if n == nil {
		return
	}
	f := functionParts{node: n, of: declares, self: declares, typeParams: n.TypeParameters, params: n.Parameters, rest: n.RestParameter, returns: n.ReturnTypeAnnotation, hasBody: n.Body != nil}
	if n.Body != nil {
		f.body = n.Body.Statements
	}
	f.raise(n.LoweredParams, n.LoweredStmts)
	if declares != nil || n.Name == nil {
		w.function(f)
		return
	}
	// A function expression's name is its own, and never reported.
	own := &nameTable{}
	own.get(n.Name.Value).meanings = valueMeaning
	w.within(&nameScope{names: own}, func() { w.function(f) })
}

func (w *unusedWalk) signature(of *usedName, declare bool, n *parser.FunctionSignature) {
	w.inAmbient(declare, func() {
		w.function(functionParts{node: n, of: of, self: of, typeParams: n.TypeParameters, params: n.Parameters, rest: n.RestParameter, returns: n.ReturnTypeAnnotation})
	})
}

func (w *unusedWalk) function(f functionParts) {
	names := &nameTable{}
	scope := &nameScope{names: names, self: f.self}
	for _, tp := range f.typeParams {
		if tp != nil && tp.Name != nil {
			name := names.get(tp.Name.Value)
			name.meanings |= typeMeaning
			name.typeParameter = true
		}
	}
	parameter := func(id *parser.Identifier, pattern parser.Expression, d *nameDecl) {
		switch {
		case !isNilNode(pattern):
			w.declarePattern(pattern, &bindingPattern{parameter: true}, names, false, false)
		case id != nil:
			w.declared(names, id, valueMeaning, false, false, d)
		}
	}
	for _, p := range f.params {
		if p != nil && !p.IsThis {
			parameter(p.Name, p.Pattern, &nameDecl{parameter: p})
		}
	}
	if f.rest != nil {
		parameter(f.rest.Name, f.rest.Pattern, &nameDecl{restParam: true})
	}
	member := w.members.enterFunction(f.node)
	w.within(scope, func() {
		w.declareAll(f.body, names, true)
		w.hoistVars(f.body, names)

		scope.inParameters = true
		w.constraints(f.typeParams)
		for _, p := range f.params {
			if p == nil {
				continue
			}
			for _, d := range p.Decorators {
				w.visit(d)
			}
			w.visitPattern(p.Pattern)
			w.visitType(p.TypeAnnotation)
			w.visit(p.DefaultValue)
		}
		if f.rest != nil {
			w.visitPattern(f.rest.Pattern)
			w.visitType(f.rest.TypeAnnotation)
		}
		w.visitType(f.returns)
		scope.inParameters = false

		w.statements(f.body)
		w.visit(f.result)
	})
	w.members.inFunction = member
	if f.hasBody {
		w.checkNames(names)
	}
	w.checkTypeParameters(f.of, f.node, f.typeParams, names)
}

// typeParameters declares type parameters in names and visits their
// constraints and defaults.
func (w *unusedWalk) typeParameters(params []*parser.TypeParameter, names *nameTable) {
	for _, tp := range params {
		if tp != nil && tp.Name != nil {
			names.get(tp.Name.Value).meanings |= typeMeaning
		}
	}
	w.constraints(params)
}

func (w *unusedWalk) constraints(params []*parser.TypeParameter) {
	for _, tp := range params {
		if tp != nil {
			w.visitType(tp.Constraint)
			w.visitType(tp.DefaultType)
		}
	}
}

// --- Classes, interfaces, enums -------------------------------------------------

// ownTypeParams is the scope of the type parameters a class or interface
// declares, which all its declarations share.
func ownTypeParams(of *usedName) *nameTable {
	if of == nil {
		return &nameTable{}
	}
	return &of.typeParams
}

// overloads names the declarations of the methods of one body, so that only
// the last of a method's reports its type parameters.
type overloads map[string]*usedName

func (o overloads) add(name string, node parser.Node) *usedName {
	if name == "" {
		return nil
	}
	if o[name] == nil {
		o[name] = &usedName{name: name}
	}
	return o[name]
}

// class visits a class: of is the name a declaration declares, expression the
// name of a class expression.
func (w *unusedWalk) class(of *usedName, node parser.Node, expression *parser.Identifier, params []*parser.TypeParameter, super parser.Expression, superArgs, implements []parser.Expression, decorators []*parser.Decorator, body *parser.ClassBody) {
	if expression != nil {
		own := &nameTable{}
		name := own.get(expression.Value)
		name.meanings = valueMeaning | typeMeaning
		if body != nil {
			name.classBody = tokenPos(body.Token)
		}
		w.within(&nameScope{names: own}, func() {
			w.class(nil, node, nil, params, super, superArgs, implements, decorators, body)
		})
		return
	}
	names := ownTypeParams(of)
	if of != nil && body != nil {
		of.classBody = tokenPos(body.Token)
	}
	w.within(&nameScope{names: names, self: of}, func() {
		for _, d := range decorators {
			w.visit(d)
		}
		w.typeParameters(params, names)
		w.visit(super)
		w.typesOf(superArgs)
		w.typesOf(implements)
		if body != nil {
			w.classDocTypes(body)
			w.classBody(of, body)
		}
	})
	w.checkTypeParameters(of, node, params, names)
}

func (w *unusedWalk) classBody(of *usedName, body *parser.ClassBody) {
	outer := w.members.inFunction
	defer func() { w.members.inFunction = outer }()
	w.members.inFunction = nil
	class := w.members.declareClass(w.c, body, of)
	if !w.ambient {
		w.checks = append(w.checks, func() { w.reportMembers(class) })
	}

	methods := overloads{}
	for _, m := range body.MethodSigs {
		if m != nil {
			if name := methods.add(memberKey(m.Key, m.IsStatic), m); name != nil {
				name.addContainer(m, false, tokenPos(m.Token))
			}
		}
	}
	for _, m := range body.Methods {
		if m != nil && m.Value != nil {
			if name := methods.add(memberKey(m.Key, m.IsStatic), m); name != nil {
				name.addContainer(m.Value, false, tokenPos(m.Token))
			}
		}
	}
	decorate := func(ds []*parser.Decorator) {
		for _, d := range ds {
			w.visit(d)
		}
	}
	for _, m := range body.MethodSigs {
		if m == nil {
			continue
		}
		w.propertyName(m.Key)
		w.function(functionParts{node: m, of: methods[memberKey(m.Key, m.IsStatic)], typeParams: m.TypeParameters, params: m.Parameters, rest: m.RestParameter, returns: m.ReturnTypeAnnotation})
	}
	for _, m := range body.ConstructorSigs {
		if m != nil {
			w.function(functionParts{node: m, typeParams: m.TypeParameters, params: m.Parameters, rest: m.RestParameter, returns: m.ReturnTypeAnnotation})
		}
	}
	for _, m := range body.Methods {
		if m == nil || m.Value == nil {
			continue
		}
		decorate(m.Decorators)
		w.propertyName(m.Key)
		n := m.Value
		f := functionParts{node: n, of: methods[memberKey(m.Key, m.IsStatic)], typeParams: n.TypeParameters, params: n.Parameters, rest: n.RestParameter, returns: n.ReturnTypeAnnotation, hasBody: n.Body != nil}
		if n.Body != nil {
			f.body = n.Body.Statements
		}
		f.raise(n.LoweredParams, n.LoweredStmts)
		w.function(f)
	}
	for _, p := range body.Properties {
		if p == nil {
			continue
		}
		decorate(p.Decorators)
		w.propertyName(p.Key)
		w.visitType(p.TypeAnnotation)
		w.visit(p.Value)
	}
	for _, b := range body.StaticInitializers {
		if b == nil {
			continue
		}
		// tsc does not report the names a static block declares.
		names := &nameTable{}
		w.within(&nameScope{names: names}, func() {
			w.declareAll(b.Statements, names, false)
			w.hoistVars(b.Statements, names)
			w.statements(b.Statements)
		})
	}
	for _, s := range body.IndexSignatures {
		if s != nil {
			w.visitType(s.KeyType)
			w.visitType(s.ValueType)
		}
	}
}

func (w *unusedWalk) interfaceDeclaration(n *parser.InterfaceDeclaration) {
	of := w.declaredName(n.Name)
	names := ownTypeParams(of)
	w.within(&nameScope{names: names, self: of}, func() {
		w.typeParameters(n.TypeParameters, names)
		w.typesOf(n.Extends)
		methods := overloads{}
		for _, p := range n.Properties {
			if p == nil {
				continue
			}
			w.visit(p.ComputedName)
			w.visitType(p.KeyType)
			w.visitType(p.ValueType)
			w.visitType(p.WriteType)
			w.memberType(methods, p.Name, p.Type, p.IsMethod, p.IsConstructorSignature)
		}
	})
	w.checkTypeParameters(of, n, n.TypeParameters, names)
}

// memberType visits the type of a member of an interface or type literal. A
// method, call or construct signature shares its type parameters' report with
// its overloads.
func (w *unusedWalk) memberType(methods overloads, name *parser.Identifier, t parser.Expression, method, construct bool) {
	key := ""
	switch {
	case construct:
		key = "new()"
	case name == nil:
		key = "()"
	case method:
		key = name.Value
	}
	switch fn := t.(type) {
	case *parser.FunctionTypeExpression:
		if fn.IsMethodSignature && key != "" {
			w.functionType(methods.add(key, fn), fn)
			return
		}
	case *parser.ConstructorTypeExpression:
		if construct {
			w.constructorType(methods.add(key, fn), fn)
			return
		}
	}
	w.visitType(t)
}

func (w *unusedWalk) enum(n *parser.EnumDeclaration) {
	of := w.declaredName(n.Name)
	scope := &nameScope{self: of}
	if of != nil {
		scope.names = &of.members
	}
	w.within(scope, func() {
		for _, m := range n.Members {
			if m != nil {
				w.visit(m.Value)
			}
		}
	})
}

// --- Types ----------------------------------------------------------------------

// namespace uses the leftmost name of the qualifier of a type.
func (w *unusedWalk) namespace(e parser.Node) {
	switch n := e.(type) {
	case *parser.Identifier:
		w.use(n.Value, namespaceMeaning, true)
	case *parser.MemberExpression:
		w.namespace(n.Object)
	case *parser.GenericTypeRef:
		if n.Qualifier != nil {
			w.namespace(n.Qualifier)
		} else {
			w.namespace(n.Name)
		}
	}
}

// visitType visits a type.
func (w *unusedWalk) visitType(node parser.Node) {
	if isNilNode(node) {
		return
	}
	switch n := node.(type) {
	case *parser.Identifier:
		w.use(n.Value, typeMeaning, true)
	case *parser.GenericTypeRef:
		if n.Qualifier != nil {
			w.namespace(n.Qualifier)
		} else {
			w.visitType(n.Name)
		}
		w.typesOf(n.TypeArguments)
	case *parser.MemberExpression:
		w.namespace(n.Object)
	case *parser.TypeofTypeExpression:
		if n.Import == nil {
			w.use(n.Identifier, valueMeaning, true)
		}
	case *parser.TypePredicateExpression:
		w.visitType(n.Type)
	case *parser.InferTypeExpression:
		w.visitType(n.Constraint)
		if w.inferred == nil {
			break
		}
		name := w.inferred.get(n.TypeParameter)
		name.meanings |= typeMeaning
		if w.ambient || startsWithUnderscore(n.TypeParameter) {
			break
		}
		w.checks = append(w.checks, func() {
			if name.uses&typeMeaning == 0 {
				w.reportInfer(n)
			}
		})
	case *parser.ConditionalTypeExpression:
		w.visitType(n.CheckType)
		inferred := &nameTable{}
		outer := w.inferred
		w.inferred = inferred
		w.visitType(n.ExtendsType)
		w.inferred = outer
		w.within(&nameScope{names: inferred}, func() { w.visitType(n.TrueType) })
		w.visitType(n.FalseType)
	case *parser.MappedTypeExpression:
		names := &nameTable{}
		if n.TypeParameter != nil {
			names.get(n.TypeParameter.Value).meanings = typeMeaning
		}
		w.within(&nameScope{names: names}, func() {
			w.visitType(n.ConstraintType)
			w.visitType(n.NameType)
			w.visitType(n.ValueType)
		})
	case *parser.FunctionTypeExpression:
		w.functionType(nil, n)
	case *parser.ConstructorTypeExpression:
		w.constructorType(nil, n)
	case *parser.ObjectTypeExpression:
		methods := overloads{}
		for _, p := range n.Properties {
			if p == nil {
				continue
			}
			w.visit(p.ComputedName)
			w.visitType(p.KeyType)
			w.visitType(p.ValueType)
			w.visitType(p.WriteType)
			w.typesOf(p.Parameters)
			w.visitType(p.ReturnType)
			w.memberType(methods, p.Name, p.Type, true, p.IsConstructSignature)
		}
	case *parser.TupleTypeExpression:
		if len(n.Elements) > 0 {
			for _, e := range n.Elements {
				w.visitType(e.Type)
			}
			break
		}
		w.children(node, w.visitType)
	case *parser.ImportTypeExpression:
	default:
		w.children(node, w.visitType)
	}
}

func (w *unusedWalk) functionType(of *usedName, n *parser.FunctionTypeExpression) {
	w.signatureType(of, n, n.TypeParameters, n.ParameterNames, n.Parameters, n.RestParameter, n.ThisType, n.ReturnType)
}

func (w *unusedWalk) constructorType(of *usedName, n *parser.ConstructorTypeExpression) {
	w.signatureType(of, n, n.TypeParameters, n.ParameterNames, n.Parameters, n.RestParameter, nil, n.ReturnType)
}

func (w *unusedWalk) signatureType(of *usedName, node parser.Node, typeParams []*parser.TypeParameter, paramNames []string, params []parser.Expression, rest, this, returns parser.Expression) {
	if of != nil {
		of.addContainer(node, false, len(of.containers))
	}
	names := &nameTable{}
	for _, name := range paramNames {
		names.get(name).meanings |= valueMeaning
	}
	w.within(&nameScope{names: names}, func() {
		w.typeParameters(typeParams, names)
		w.typesOf(params)
		w.visitType(rest)
		w.visitType(this)
		w.visitType(returns)
	})
	w.checkTypeParameters(of, node, typeParams, names)
}

// --- JSX ------------------------------------------------------------------------

func (w *unusedWalk) jsx(n *parser.JSXElement) {
	if w.c.jsxRuntimeModule() == "" {
		// The factory the element compiles to a call of.
		w.use(w.c.jsxFactoryNamespace(n.IsFragment()), anyMeaning, true)
		if n.IsFragment() {
			w.use(w.c.jsxFactoryNamespace(false), anyMeaning, true)
		}
	}
	if !isIntrinsicJSXTag(n.TagName) {
		w.visit(n.TagName)
	}
	w.typesOf(n.TypeArguments)
	for _, a := range n.Attributes {
		if a != nil {
			w.visit(a.Value)
			w.visit(a.Spread)
		}
	}
	w.visitAll(n.Children)
}
