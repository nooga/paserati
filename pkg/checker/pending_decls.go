package checker

import (
	"fmt"

	"github.com/nooga/paserati/pkg/parser"
	"github.com/nooga/paserati/pkg/types"
)

// Declarations are checked in source order, but a name may be used above its
// declaration. tsc resolves a symbol when it is first asked for; here a scope
// keeps the declarations it has not reached yet, and a lookup that meets one
// checks it then (Environment.settlePending).

// declareOnDemand registers the check of a declaration of name in the current
// scope and returns it. It runs once, in the context it was registered in:
// when the pass reaches the declaration, or when the name is looked up before.
func (c *Checker) declareOnDemand(name string, run func()) func() {
	once := c.inThisContext(run)
	if c.env.pending == nil {
		c.env.pending = map[string][]func(){}
	}
	c.env.pending[name] = append(c.env.pending[name], once)
	return once
}

// declareClassOnDemand is declareOnDemand for a class. Only an extends clause
// needs one that early: a type that names it is a forward reference.
func (c *Checker) declareClassOnDemand(name string, run func()) func() {
	once := c.inThisContext(run)
	if c.env.pendingClasses == nil {
		c.env.pendingClasses = map[string]func(){}
	}
	c.env.pendingClasses[name] = once
	return once
}

// inThisContext returns run as a function that runs at most once, in the
// current scope and namespace.
func (c *Checker) inThisContext(run func()) func() {
	env, ambient, names, depth := c.env, c.inAmbientNamespace, c.namespaceNames, c.namespaceBodyDepth
	done := false
	return func() {
		if done {
			return
		}
		done = true
		c.inScope(env, func() {
			c.inAmbientNamespace, c.namespaceNames, c.namespaceBodyDepth = ambient, names, depth
			run()
		})
	}
}

// inScope runs the check of a declaration of env, asked for by whatever is
// being checked now, as though from the top level of the program.
func (c *Checker) inScope(env *Environment, run func()) {
	defer c.outsideCalls()()
	outerEnv, outerAmbient, outerNames, outerDepth := c.env, c.inAmbientNamespace, c.namespaceNames, c.namespaceBodyDepth
	outerRef, outerErrors, outerSpeculating := c.currentForwardRef, c.errors, c.speculating
	c.env, c.inAmbientNamespace, c.namespaceNames, c.namespaceBodyDepth = env, false, nil, 0
	c.currentForwardRef, c.errors, c.speculating = nil, nil, 0
	defer func() {
		own := c.errors
		c.env, c.inAmbientNamespace, c.namespaceNames, c.namespaceBodyDepth = outerEnv, outerAmbient, outerNames, outerDepth
		c.currentForwardRef, c.errors, c.speculating = outerRef, outerErrors, outerSpeculating
		if c.speculating > 0 {
			// The declaration is checked once: its errors stand even if what
			// asked for it was only a try.
			c.settledErrors = append(c.settledErrors, own...)
		} else {
			c.errors = append(c.errors, own...)
		}
	}()
	run()
}

// declareNamespaceOnDemand is declareOnDemand for a namespace, which may be
// merged with a type of its name.
func (c *Checker) declareNamespaceOnDemand(name string, run func()) func() {
	once := c.inThisContext(run)
	if c.env.pendingChildren == nil {
		c.env.pendingChildren = map[string][]func(){}
	}
	c.env.pendingChildren[name] = append(c.env.pendingChildren[name], once)
	return once
}

// declareInterfaceLater makes the name of an interface of a namespace body
// known before its declaration is checked, as Pass 0 does at the top level:
// checking it on demand would leave many interfaces that mention each other
// half declared at once.
func (c *Checker) declareInterfaceLater(node *parser.InterfaceDeclaration, exported bool, run func()) func() {
	env, name := c.env, node.Name.Value
	if env.namespace == nil || c.builtinInterface(name) != nil {
		return run
	}
	if exported && env.typeAliases[name] == nil {
		// Merges with the same-named exported interface of another body.
		switch prev := env.namespace.TypeMembers[name].(type) {
		case *types.GenericType:
			env.DefineTypeAlias(name, prev)
		case *types.ObjectType:
			if prev.IsInterface || prev.Pending {
				env.DefineTypeAlias(name, prev)
			}
		}
	}
	if env.typeAliases[name] != nil {
		return run
	}
	if len(node.TypeParameters) == 0 {
		placeholder := &types.ObjectType{Properties: map[string]types.Type{}, OptionalProperties: map[string]bool{}}
		c.markClassPlaceholder(placeholder)
		env.DefineTypeAlias(name, placeholder)
		return run
	}
	if env.pendingChildren[name] != nil {
		// FIXME: a namespace declared above the generic interface it is
		// merged with has the name, and the interface is lost (`namespace
		// List {...}; interface List<T>`). Binding both needs instantiations
		// of one generic related by variance first: Immutable.js's
		// collections, declared so, extend and return each other's, which the
		// member by member relation follows for minutes.
		return run
	}
	if env.laterInterfaces == nil {
		env.laterInterfaces = map[string]bool{}
	}
	env.laterInterfaces[name] = true
	return func() {
		delete(env.laterInterfaces, name)
		run()
	}
}

// referenceTo is a reference to the type name this scope declares, to resolve
// once that is checked.
func (e *Environment) referenceTo(name string) *types.GenericTypeAliasForwardReference {
	return &types.GenericTypeAliasForwardReference{AliasName: name, Scope: func(n string) (types.Type, bool) {
		if e.laterInterfaces[n] || e.typeAliases[n] == nil && e.declaresLater(n) {
			return nil, false
		}
		return e.ResolveType(n)
	}}
}

// noteLaterTypes makes the types a block declares known in all of it.
func (c *Checker) noteLaterTypes(stmts []parser.Statement) {
	for _, stmt := range stmts {
		if enum := enumOf(stmt); enum != nil {
			if c.blockEnums == nil {
				c.blockEnums = map[*parser.EnumDeclaration]func(){}
			}
			c.blockEnums[enum] = c.declareOnDemand(enum.Name.Value, func() { c.checkEnumDeclaration(enum) })
			continue
		}
		name := declaredTypeName(stmt)
		if name == "" {
			continue
		}
		switch s := stmt.(type) {
		case *parser.NamespaceDeclaration:
		case *parser.TypeAliasStatement:
			c.declareOnDemand(name, func() { c.checkTypeAliasStatement(s) })
		default:
			if c.env.laterTypes == nil {
				c.env.laterTypes = map[string]bool{}
			}
			c.env.laterTypes[name] = true
		}
	}
}

// declaresLater reports whether this scope declares a type name whose
// declaration has not been checked yet, and which hides one from outside it.
func (e *Environment) declaresLater(name string) bool {
	if !e.laterTypes[name] && e.pendingClasses[name] == nil || e.outer == nil {
		return false
	}
	if _, found := e.outer.ResolveType(name); found {
		return true
	}
	_, _, found := e.outer.Resolve(name)
	return found
}

// notReached reports whether t stands for a type whose declaration has not
// been checked yet.
func notReached(t types.Type) bool {
	switch tt := t.(type) {
	case *types.ObjectType:
		return tt.Incomplete()
	case *types.GenericType:
		return tt.AwaitsBases()
	case *types.GenericTypeAliasForwardReference:
		if tt.Scope == nil || len(tt.TypeArguments) > 0 {
			return false
		}
		_, found := tt.Scope(tt.AliasName)
		return !found
	}
	return false
}

// settlePending checks the declarations of name this scope has not reached yet
// and reports whether there were any.
func (e *Environment) settlePending(name string) bool {
	decls := e.pending[name]
	delete(e.pending, name)
	for _, run := range decls {
		run()
	}
	return e.settlePendingChildren(name) || len(decls) > 0
}

// settlePendingChildren is settlePending for the namespaces called name.
func (e *Environment) settlePendingChildren(name string) bool {
	settled := false
	for len(e.pendingChildren[name]) > 0 {
		run := e.pendingChildren[name][0]
		e.pendingChildren[name] = e.pendingChildren[name][1:]
		run()
		settled = true
	}
	return settled
}

// settlePendingClass checks the class name that the innermost scope declaring
// it has not reached yet, and reports whether there was one.
func (c *Checker) settlePendingClass(name string) bool {
	for e := c.env; e != nil; e = e.outer {
		if _, declared := e.symbols[name]; declared {
			return false
		}
		if run := e.pendingClasses[name]; run != nil {
			delete(e.pendingClasses, name)
			run()
			return true
		}
	}
	return false
}

// exportedValue is the value a namespace body sees by name because another body
// of the namespace exports it.
func (e *Environment) exportedValue(name string) (types.Type, bool) {
	if e.namespace == nil {
		return nil, false
	}
	t, ok := e.namespace.ValueShape.Props()[name]
	return t, ok && t != nil
}

// exportedType is exportedValue for types.
func (e *Environment) exportedType(name string) (types.Type, bool) {
	if e.namespace == nil {
		return nil, false
	}
	t, ok := e.namespace.TypeMembers[name]
	return t, ok && t != nil
}

// enumOf returns the enum a statement declares, with or without `export`.
func enumOf(stmt parser.Statement) *parser.EnumDeclaration {
	if exp, ok := stmt.(*parser.ExportNamedDeclaration); ok && exp != nil {
		stmt = exp.Declaration
	}
	if es, ok := stmt.(*parser.ExpressionStatement); ok && es != nil {
		if enum, ok := es.Expression.(*parser.EnumDeclaration); ok && enum != nil && enum.Name != nil {
			return enum
		}
	}
	return nil
}

// deferTopLevelEnums registers the program's enums, to be checked when Pass 1
// reaches them or a name asks for them.
func (c *Checker) deferTopLevelEnums(stmts []parser.Statement) map[*parser.EnumDeclaration]func() {
	enums := map[*parser.EnumDeclaration]func(){}
	for _, stmt := range stmts {
		if enum := enumOf(stmt); enum != nil {
			c.declareBlockScopedEnum(enum)
			enums[enum] = c.declareOnDemand(enum.Name.Value, func() { c.checkEnumDeclaration(enum) })
		}
	}
	return enums
}

// declareLater names the functions and variables a namespace body declares:
// its classes are checked before those are defined.
func (e *Environment) declareLater(stmts []parser.Statement) {
	e.laterValues, e.laterExports = map[string]bool{}, map[string]bool{}
	for _, stmt := range stmts {
		if name := functionSignatureName(stmt); name != "" {
			e.laterValues[name] = true
		}
		if exp, ok := stmt.(*parser.ExportNamedDeclaration); ok && exp != nil {
			for _, s := range exp.Specifiers {
				if spec, ok := s.(*parser.ExportNamedSpecifier); ok && spec.Exported != nil {
					e.laterExports[getExportSpecName(spec.Exported)] = true
				}
			}
			stmt = exp.Declaration
		}
		if stmt == nil {
			continue
		}
		if es, ok := stmt.(*parser.ExpressionStatement); ok && es != nil {
			if fn, ok := es.Expression.(*parser.FunctionLiteral); ok && fn != nil && fn.Name != nil {
				e.laterValues[fn.Name.Value] = true
			}
			continue
		}
		for _, name := range parser.DeclaredNames(stmt) {
			e.laterValues[name] = true
		}
	}
}

// functionSignatureName is the name of the function a statement declares
// without a body, with or without `export`.
func functionSignatureName(stmt parser.Statement) string {
	if exp, ok := stmt.(*parser.ExportNamedDeclaration); ok && exp != nil {
		stmt = exp.Declaration
	}
	switch s := stmt.(type) {
	case *parser.ExportDefaultDeclaration:
		if s != nil {
			if sig, ok := s.Declaration.(*parser.FunctionSignature); ok && sig != nil && sig.Name != nil {
				return sig.Name.Value
			}
		}
	case *parser.FunctionSignature:
		if s != nil && s.Name != nil {
			return s.Name.Value
		}
	case *parser.ExpressionStatement:
		if s != nil {
			if sig, ok := s.Expression.(*parser.FunctionSignature); ok && sig != nil && sig.Name != nil {
				return sig.Name.Value
			}
		}
	}
	return ""
}

// declaredLater reports whether name, which did not resolve, is a function or
// variable whose declaration a later pass defines. It notes that whatever is
// being checked used one.
func (c *Checker) declaredLater(name string) bool {
	if c.deferMethodBodies && c.programHoistedNames[name] {
		c.usedLaterValue = true
		return true
	}
	for e := c.env; e != nil; e = e.outer {
		if e.laterValues[name] {
			c.usedLaterValue = true
			return true
		}
	}
	return false
}

// noteExport records that the namespace body this scope belongs to exports a
// type, a class or a namespace called name.
func (e *Environment) noteExport(name string) {
	if e.exportedNames == nil {
		e.exportedNames = map[string]bool{}
	}
	e.exportedNames[name] = true
}

// namespaceMember is the type, class or namespace N.name names. A declaration
// of it that the checker has not reached yet is checked now; one being checked
// is what is known of it so far, or a reference to what it will be.
func (c *Checker) namespaceMember(ns *types.NamespaceType, name string) types.Type {
	if t := ns.LookupTypeMember(name); t != nil {
		return t
	}
	var declaring *Environment
	for _, body := range c.namespaceBodies[ns] {
		if !body.exportedNames[name] {
			continue
		}
		body.settlePending(name)
		if run := body.pendingClasses[name]; run != nil {
			delete(body.pendingClasses, name)
			run()
		}
		if t := ns.LookupTypeMember(name); t != nil {
			return t
		}
		if t, ok := body.ResolveTypeLocal(name); ok && t != nil {
			return t
		}
		declaring = body
	}
	if declaring != nil {
		return declaring.referenceTo(name)
	}
	return nil
}

// namespaceChild is the namespace N.name names, also where a type of the name
// is merged with it; nil when there is none. Every declaration of it in the
// bodies of N counts, reached or not: each may add members.
func (c *Checker) namespaceChild(ns *types.NamespaceType, name string) *types.NamespaceType {
	for _, body := range c.namespaceBodies[ns] {
		if body.exportedNames[name] {
			body.settlePending(name)
		}
	}
	child, _ := c.namespaceMember(ns, name).(*types.NamespaceType)
	if child == nil {
		child = ns.Merged[name]
	}
	for _, body := range c.namespaceBodies[ns] {
		if child == nil && body.exportedNames[name] {
			child = body.mergedNamespaces[name]
		}
	}
	return child
}

// declaredTypeName is the name of the type, class, enum or namespace a
// statement of a namespace body declares.
func declaredTypeName(stmt parser.Statement) string {
	var name *parser.Identifier
	switch s := stmt.(type) {
	case *parser.InterfaceDeclaration:
		name = s.Name
	case *parser.TypeAliasStatement:
		name = s.Name
	case *parser.NamespaceDeclaration:
		name = s.Name
	case *parser.ClassDeclaration:
		name = s.Name
	case *parser.ImportEqualsDeclaration:
		if s.IsExported {
			name = s.Name
		}
	case *parser.ExpressionStatement:
		if enum := enumOf(s); enum != nil {
			name = enum.Name
		}
	}
	if name == nil {
		return ""
	}
	return name.Value
}

// nestedNamespace is the namespace a dotted name denotes, also where it is
// merged with a class, function or interface; nil when it denotes none.
func (c *Checker) nestedNamespace(expr parser.Expression) *types.NamespaceType {
	switch e := expr.(type) {
	case *parser.Identifier:
		c.resolvePendingNamespace(e.Value)
		t, _ := c.env.ResolveType(e.Value)
		if ns, ok := t.(*types.NamespaceType); ok {
			return ns
		}
		return c.env.ResolveQualifier(e.Value)
	case *parser.MemberExpression:
		prop, ok := e.Property.(*parser.Identifier)
		if outer := c.nestedNamespace(e.Object); ok && outer != nil {
			return c.namespaceChild(outer, prop.Value)
		}
	}
	return nil
}

// settleQualifiedBase checks the class N.name an extends clause names when the
// checker has not reached it yet, and reports the use of a class above its
// declaration (tsc's checkPropertyNotUsedBeforeDeclaration). It reports whether
// the class is being checked right now: it is what asked for this one.
func (c *Checker) settleQualifiedBase(qualifier parser.Expression, name *parser.Identifier) (inProgress bool) {
	ns := c.nestedNamespace(qualifier)
	if ns == nil {
		return false
	}
	for _, body := range c.namespaceBodies[ns] {
		if !body.exportedNames[name.Value] {
			continue
		}
		if run := body.pendingClasses[name.Value]; run != nil {
			delete(body.pendingClasses, name.Value)
			run()
		}
		pos, declared := body.classPositions[name.Value]
		if _, published := ns.ValueShape.Props()[name.Value]; declared && !published {
			inProgress = true
		}
		if declared && name.Token != nil && name.Token.StartPos < pos &&
			c.functionNestingDepth == 0 && !c.inAmbientNamespace && !c.inDeclarationFile() {
			c.addErrorWithCode(name, tsClassUsedBefore, fmt.Sprintf("Class '%s' used before its declaration.", name.Value))
		}
	}
	return inProgress
}

// declaresClassAfter reports whether name is a class that the namespace body
// it is declared in declares below this use. A class above it may not be
// checked yet either: what is being checked now may be asked for early.
func (e *Environment) declaresClassAfter(name *parser.Identifier) bool {
	for ; e != nil; e = e.outer {
		if pos, ok := e.classPositions[name.Value]; ok {
			return name.Token != nil && name.Token.StartPos < pos
		}
	}
	return false
}

// declaresLaterValue reports whether a body of the namespace qualifier names
// declares the function or variable name, which has no type yet.
func (c *Checker) declaresLaterValue(qualifier parser.Expression, name string) bool {
	ns := c.nestedNamespace(qualifier)
	if ns == nil {
		return false
	}
	for _, body := range c.namespaceBodies[ns] {
		if body.laterValues[name] || body.laterExports[name] {
			return true
		}
	}
	return false
}
