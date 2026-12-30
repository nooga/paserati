package checker

import (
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
		outerEnv, outerAmbient, outerNames, outerDepth := c.env, c.inAmbientNamespace, c.namespaceNames, c.namespaceBodyDepth
		c.env, c.inAmbientNamespace, c.namespaceNames, c.namespaceBodyDepth = env, ambient, names, depth
		defer func() {
			c.env, c.inAmbientNamespace, c.namespaceNames, c.namespaceBodyDepth = outerEnv, outerAmbient, outerNames, outerDepth
		}()
		run()
	}
}

// settlePending checks the declarations of name this scope has not reached yet
// and reports whether there were any.
func (e *Environment) settlePending(name string) bool {
	decls := e.pending[name]
	if len(decls) == 0 {
		return false
	}
	delete(e.pending, name)
	for _, run := range decls {
		run()
	}
	return true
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
			enums[enum] = c.declareOnDemand(enum.Name.Value, func() { c.checkEnumDeclaration(enum) })
		}
	}
	return enums
}

// declareLater names the functions and variables a namespace body declares:
// its classes are checked before those are defined.
func (e *Environment) declareLater(stmts []parser.Statement) {
	e.laterValues = map[string]bool{}
	for _, stmt := range stmts {
		if name := functionSignatureName(stmt); name != "" {
			e.laterValues[name] = true
		}
		if exp, ok := stmt.(*parser.ExportNamedDeclaration); ok && exp != nil {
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
