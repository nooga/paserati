package checker

import (
	"github.com/nooga/paserati/pkg/parser"
	"github.com/nooga/paserati/pkg/types"
)

// A class's members may be declared with what its own static members hold:
//
//	class HttpError extends Error {
//	  static readonly codes = { 404: "Not Found" } as const;
//	  constructor(readonly status: keyof typeof HttpError.codes) { … }
//	}
//
// The constructor type only exists once every member has its type, so until
// then such a query is answered from the class body.

// openClass is a class whose members are being given their types.
type openClass struct {
	name       string
	body       *parser.ClassBody
	superClass parser.Expression
	env        *Environment
	known      map[string]types.Type
}

// openClassBody lets type queries of the class that placeholder stands for
// find its static members; the result ends that.
func (c *Checker) openClassBody(placeholder types.Type, node *parser.ClassDeclaration) func() {
	if c.openClasses == nil {
		c.openClasses = map[types.Type]*openClass{}
	}
	c.openClasses[placeholder] = &openClass{name: node.Name.Value, body: node.Body, superClass: node.SuperClass, env: c.env, known: map[string]types.Type{}}
	return func() { delete(c.openClasses, placeholder) }
}

// openClassMember is the type of the static member name of a class still
// being checked.
func (c *Checker) openClassMember(class *openClass, name string) types.Type {
	if t, ok := class.known[name]; ok {
		return t
	}
	class.known[name] = types.Any // while it is worked out from itself
	env, this, context := c.env, c.currentThisType, c.currentClassContext
	c.env = class.env
	c.setClassContext(class.name, types.AccessContextStaticMethod)
	var t types.Type
	c.speculate(func() { t = c.staticMemberType(class, name) })
	c.env, c.currentThisType, c.currentClassContext = env, this, context
	if t == nil {
		t = types.Any
	}
	class.known[name] = t
	return t
}

func (c *Checker) staticMemberType(class *openClass, name string) types.Type {
	for _, p := range class.body.Properties {
		if p.IsStatic && c.extractPropertyName(p.Key) == name {
			t := c.inferPropertyType(p)
			if p.Optional && c.strictNullChecks && t != nil {
				t = types.NewUnionType(t, types.Undefined)
			}
			return t
		}
	}
	for _, m := range class.body.Methods {
		if !m.IsStatic || c.extractPropertyName(m.Key) != name {
			continue
		}
		t := c.inferMethodType(m)
		if m.Kind != "getter" && m.Kind != "setter" {
			return c.methodTypeWithOverloads(class.body, m, t)
		}
		if fn, ok := t.(*types.ObjectType); ok && m.Kind == "getter" && len(fn.CallSigs()) > 0 {
			return fn.CallSigs()[0].ReturnType
		}
	}
	if base, ok := class.superClass.(*parser.Identifier); ok {
		if baseType, _, found := c.env.Resolve(base.Value); found {
			inherited, _ := c.walkTypeofPath(base, []string{base.Value, name}, baseType)
			return inherited
		}
	}
	return nil
}

// classIsOpen reports whether members of a class called name are still being
// given their types.
func (c *Checker) classIsOpen(name string) bool {
	for _, class := range c.openClasses {
		if class.name == name {
			return true
		}
	}
	return false
}
