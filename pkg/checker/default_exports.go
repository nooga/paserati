package checker

import (
	"github.com/nooga/paserati/pkg/parser"
	"github.com/nooga/paserati/pkg/types"
)

// `export default class C {}` and `export default function f() {}` declare C
// and f in their module like any other declaration: the name is known to the
// whole module, above the statement too.

// defaultExportedClass returns the declaration of the named class stmt exports
// as default, or nil. It is the same one each time.
func (c *Checker) defaultExportedClass(stmt parser.Statement) *parser.ClassDeclaration {
	exp, ok := stmt.(*parser.ExportDefaultDeclaration)
	if !ok || exp == nil || !exp.IsDeclaration {
		return nil
	}
	cls, ok := exp.Declaration.(*parser.ClassExpression)
	if !ok || cls == nil || cls.Name == nil {
		return nil
	}
	if decl := c.defaultClasses[exp]; decl != nil {
		return decl
	}
	decl := &parser.ClassDeclaration{
		Token:          cls.Token,
		Name:           cls.Name,
		TypeParameters: cls.TypeParameters,
		SuperClass:     cls.SuperClass,
		SuperTypeArgs:  cls.SuperTypeArgs,
		Implements:     cls.Implements,
		Body:           cls.Body,
		IsAbstract:     cls.IsAbstract,
	}
	if c.defaultClasses == nil {
		c.defaultClasses = map[*parser.ExportDefaultDeclaration]*parser.ClassDeclaration{}
	}
	c.defaultClasses[exp] = decl
	return decl
}

// checkDefaultExportedClass checks decl, the class stmt exports as default,
// and types the exported expression.
func (c *Checker) checkDefaultExportedClass(stmt parser.Statement, decl *parser.ClassDeclaration) {
	c.checkClassDeclaration(decl)
	exp := stmt.(*parser.ExportDefaultDeclaration)
	if ctor, _, found := c.env.Resolve(decl.Name.Value); found && ctor != nil {
		exp.Declaration.SetComputedType(ctor)
	} else {
		exp.Declaration.SetComputedType(types.Any)
	}
}

// defaultExportedName is the name `export default` gives to what stmt
// exports: that of a class, function or interface, or the identifier itself.
func defaultExportedName(stmt parser.Statement) string {
	switch s := stmt.(type) {
	case *parser.ExportNamedDeclaration:
		if iface, ok := s.Declaration.(*parser.InterfaceDeclaration); ok && s.IsDefault && iface.Name != nil {
			return iface.Name.Value
		}
	case *parser.ExportDefaultDeclaration:
		var name *parser.Identifier
		switch d := s.Declaration.(type) {
		case *parser.Identifier:
			name = d
		case *parser.ClassExpression:
			if s.IsDeclaration {
				name = d.Name
			}
		case *parser.FunctionLiteral:
			if s.IsDeclaration {
				name = d.Name
			}
		case *parser.FunctionSignature:
			name = d.Name
		}
		if name != nil {
			return name.Value
		}
	}
	return ""
}

// checkAmbientDefaultExport handles `export default` in the body of an ambient
// module.
func (c *Checker) checkAmbientDefaultExport(stmt *parser.ExportDefaultDeclaration, ns *types.NamespaceType) {
	if stmt.Declaration == nil || c.defaultExportedClass(stmt) != nil {
		return // the class was declared, and exported, with the body's types
	}
	name := defaultExportedName(stmt)
	if _, isType := c.env.ResolveType(name); isType {
		if _, isIdent := stmt.Declaration.(*parser.Identifier); isIdent {
			c.publishDefault(ns, name)
			return
		}
	}
	if sig, ok := stmt.Declaration.(*parser.FunctionSignature); ok {
		sig.Declare = true
	}
	c.visit(stmt.Declaration)
	if name != "" {
		c.publishDefault(ns, name)
	} else if t := stmt.Declaration.GetComputedType(); t != nil {
		setNamespaceExport(ns, "default", t)
	}
}

// publishDefault exports the type and the value name has in the current scope
// as the default of ns.
func (c *Checker) publishDefault(ns *types.NamespaceType, name string) {
	if t, found := c.env.ResolveType(name); found && t != nil {
		ns.TypeMembers["default"] = t
	}
	if v, _, found := c.env.Resolve(name); found && v != nil {
		ns.ValueShape.SetProperty("default", v)
	}
}
