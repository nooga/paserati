package checker

import (
	"strings"

	"github.com/nooga/paserati/pkg/parser"
	"github.com/nooga/paserati/pkg/types"
)

// jsCtor is a JavaScript constructor function in tsc's sense: a function
// whose body assigns `this.x = ...` or whose `F.prototype` is assigned
// members. Its instances have those members (typed any here), and `this`
// inside the function and its prototype methods is the instance.
type jsCtor struct {
	inst *types.ObjectType
	// assigned collects the widened types of the constructor body's own
	// `this.x = v` assignments; declared holds `@type`-tagged ones. Once the
	// body is checked they type the instance's properties (tsc's
	// getWidenedTypeForAssignmentDeclaration).
	assigned map[string][]types.Type
	declared map[string]types.Type
	order    []string
}

// collectJSConstructors finds the constructor functions of a JavaScript
// program (see jsCtor). It also records the function literals whose `this` is
// an instance: the constructor itself and `F.prototype.m = function () {}`.
func (c *Checker) collectJSConstructors(program *parser.Program) {
	c.jsCtors = nil
	c.jsFuncThis = nil
	c.jsLiteralThis = nil
	c.jsCtorBodies = nil
	fns := map[string]*parser.FunctionLiteral{}
	props := map[string][]string{}
	protoFns := map[string][]*parser.FunctionLiteral{}
	protoLits := map[string][]*parser.ObjectLiteral{}
	has := map[string]bool{}
	add := func(name, prop string) {
		key := name + "\x00" + prop
		if !has[key] {
			has[key] = true
			props[name] = append(props[name], prop)
		}
	}
	var walk func(n parser.Node)
	walk = func(n parser.Node) {
		switch d := n.(type) {
		case *parser.ExpressionStatement:
			if fn, ok := d.Expression.(*parser.FunctionLiteral); ok && fn.Name != nil && !fn.Parenthesized {
				fns[fn.Name.Value] = fn
			}
			if m, ok := d.Expression.(*parser.MemberExpression); ok {
				// `F.prototype.k;` (with a JSDoc type) declares k.
				if f, p, ok := protoMember(m); ok {
					add(f, p)
				}
			}
			if as, ok := d.Expression.(*parser.AssignmentExpression); ok && as.Operator == "=" {
				if m, ok := as.Left.(*parser.MemberExpression); ok {
					if f, p, ok := protoMember(m); ok {
						add(f, p)
						if fl, ok := as.Value.(*parser.FunctionLiteral); ok {
							protoFns[f] = append(protoFns[f], fl)
						}
					} else if o, ok := m.Object.(*parser.Identifier); ok {
						if id, ok := m.Property.(*parser.Identifier); ok && id.Value == "prototype" {
							if lit, ok := as.Value.(*parser.ObjectLiteral); ok {
								protoLits[o.Value] = append(protoLits[o.Value], lit)
								for _, pr := range lit.Properties {
									if k, ok := pr.Key.(*parser.Identifier); ok {
										add(o.Value, k.Value)
										if fl, ok := pr.Value.(*parser.FunctionLiteral); ok {
											protoFns[o.Value] = append(protoFns[o.Value], fl)
										}
										if md, ok := pr.Value.(*parser.MethodDefinition); ok && md.Value != nil {
											protoFns[o.Value] = append(protoFns[o.Value], md.Value)
										}
									}
								}
							}
						}
					}
				}
			}
		case *parser.VarStatement:
			c.jsCtorDecls(d.Declarations, fns)
		case *parser.LetStatement:
			c.jsCtorDecls(d.Declarations, fns)
		case *parser.ConstStatement:
			c.jsCtorDecls(d.Declarations, fns)
		}
		forEachChildInScope(n, walk)
	}
	walk(program)
	for name, fn := range fns {
		var walkThis func(n parser.Node)
		var aliases map[string]bool
		walkThis = func(n parser.Node) {
			switch d := n.(type) {
			case *parser.FunctionLiteral, *parser.ClassDeclaration, *parser.ClassExpression:
				return
			case *parser.AssignmentExpression:
				if m, ok := d.Left.(*parser.MemberExpression); ok && d.Operator == "=" {
					_, isThis := m.Object.(*parser.ThisExpression)
					if id, isIdent := m.Object.(*parser.Identifier); isIdent && aliases[id.Value] {
						isThis = true // `var self = this; self.x = v`
					}
					if isThis {
						if id, ok := m.Property.(*parser.Identifier); ok {
							add(name, id.Value)
						}
					}
				}
			}
			forEachChildInScope(n, walkThis)
		}
		for _, f := range append([]*parser.FunctionLiteral{fn}, protoFns[name]...) {
			if f.Body != nil {
				aliases = parser.ThisAliases(f.Body.Statements)
				walkThis(f.Body)
			}
		}
	}
	for name, fn := range fns {
		if len(props[name]) == 0 {
			continue
		}
		inst := types.NewObjectType()
		for _, p := range props[name] {
			inst.WithProperty(p, types.Any)
		}
		if c.jsCtors == nil {
			c.jsCtors = map[string]*jsCtor{}
			c.jsFuncThis = map[*parser.FunctionLiteral]types.Type{}
		}
		ctor := &jsCtor{inst: inst}
		c.jsCtors[name] = ctor
		c.jsFuncThis[fn] = inst
		if fn.Body != nil && len(fn.TypeParameters) == 0 {
			// FIXME: a generic constructor function's instances are not
			// instantiated, so its property types are left any.
			if c.jsCtorBodies == nil {
				c.jsCtorBodies = map[*parser.BlockStatement]*jsCtor{}
			}
			c.jsCtorBodies[fn.Body] = ctor
		}
		for _, fl := range protoFns[name] {
			c.jsFuncThis[fl] = inst
		}
		// the methods of `F.prototype = { m() {} }` see an instance as `this`
		for _, lit := range protoLits[name] {
			if c.jsLiteralThis == nil {
				c.jsLiteralThis = map[*parser.ObjectLiteral]types.Type{}
			}
			c.jsLiteralThis[lit] = inst
		}
	}
}

func (c *Checker) jsCtorDecls(decls []*parser.VarDeclarator, fns map[string]*parser.FunctionLiteral) {
	for _, d := range decls {
		if fn, ok := d.Value.(*parser.FunctionLiteral); ok && d.Name != nil {
			fns[d.Name.Value] = fn
		}
	}
}

// protoMember splits `F.prototype.m` into F and m.
func protoMember(m *parser.MemberExpression) (fn, prop string, ok bool) {
	inner, ok := m.Object.(*parser.MemberExpression)
	if !ok {
		return "", "", false
	}
	o, ok := inner.Object.(*parser.Identifier)
	if !ok {
		return "", "", false
	}
	if ip, ok := inner.Property.(*parser.Identifier); !ok || ip.Value != "prototype" {
		return "", "", false
	}
	p, ok := m.Property.(*parser.Identifier)
	if !ok {
		return "", "", false
	}
	return o.Value, p.Value, true
}

// jsCtorFor returns the JavaScript constructor function a `new` callee names.
func (c *Checker) jsCtorFor(callee parser.Expression) *jsCtor {
	if id, ok := callee.(*parser.Identifier); ok {
		return c.jsCtors[id.Value]
	}
	return nil
}

// reportJSDocDiagnostics reports the errors the parser found in the JSDoc
// tags of a JavaScript program (TS8024, TS8029, TS8032).
func (c *Checker) reportJSDocDiagnostics(program *parser.Program) {
	for _, d := range program.JSDocDiagnostics {
		if d.ImplicitAny && !c.noImplicitAny {
			continue
		}
		c.addErrorWithCode(&parser.Identifier{Token: d.Token, Value: ""}, d.Code, d.Msg)
	}
}

// visitFunctionBody checks a function body; the body of a JS constructor
// function types its instance's properties from the `this.x = v`
// assignments it makes.
func (c *Checker) visitFunctionBody(body parser.Node) {
	block, _ := body.(*parser.BlockStatement)
	ctor := c.jsCtorBodies[block]
	if ctor == nil {
		c.visit(body)
		return
	}
	outer := c.jsCtorActive
	c.jsCtorActive = ctor
	c.visit(body)
	c.jsCtorActive = outer
	c.finishJSCtor(ctor)
}

// jsCtorThisAssignment handles `this.x = v` in the body of the constructor
// function being checked: it declares x rather than writing to it. It
// reports whether the assignment was handled.
func (c *Checker) jsCtorThisAssignment(node *parser.AssignmentExpression) bool {
	ctor := c.jsCtorActive
	if ctor == nil || node.Operator != "=" || c.currentThisType != types.Type(ctor.inst) {
		return false
	}
	m, ok := node.Left.(*parser.MemberExpression)
	if !ok {
		return false
	}
	if _, ok := m.Object.(*parser.ThisExpression); !ok {
		return false
	}
	prop, ok := m.Property.(*parser.Identifier)
	if !ok || strings.HasPrefix(prop.Value, "#") {
		return false
	}
	name := prop.Value
	if ctor.assigned == nil {
		ctor.assigned = map[string][]types.Type{}
		ctor.declared = map[string]types.Type{}
	}
	if _, seen := ctor.assigned[name]; !seen {
		if _, decl := ctor.declared[name]; !decl {
			ctor.order = append(ctor.order, name)
		}
	}
	declared := ctor.declared[name]
	if node.JSDocType != nil && declared == nil {
		declared = c.resolveTypeAnnotation(node.JSDocType)
		if declared != nil {
			ctor.declared[name] = declared
		}
	}
	c.visit(node.Left)
	if declared != nil {
		c.visitWithContext(node.Value, &ContextualType{ExpectedType: declared})
	} else {
		c.visit(node.Value)
	}
	rhs := node.Value.GetComputedType()
	if rhs == nil {
		rhs = types.Any
	}
	if declared != nil {
		if !c.rel.IsAssignable(rhs, declared) {
			c.reportNotAssignable(node.Left, node.Value, rhs, declared, headAssign)
		}
	} else {
		ctor.assigned[name] = append(ctor.assigned[name], c.rel.DeeplyWidenType(rhs))
	}
	node.SetComputedType(rhs)
	return true
}

// finishJSCtor types the instance properties the constructor body declared.
func (c *Checker) finishJSCtor(ctor *jsCtor) {
	for _, name := range ctor.order {
		if t := ctor.declared[name]; t != nil {
			ctor.inst.WithProperty(name, t)
			continue
		}
		var parts []types.Type
		for _, t := range ctor.assigned[name] {
			if t == types.Undefined || t == types.Null {
				continue
			}
			parts = append(parts, t)
		}
		if len(parts) == 0 {
			continue // only undefined/null: any, as tsc's JS widening
		}
		ctor.inst.WithProperty(name, types.NewUnionType(parts...))
	}
}

// isJSInstance reports whether t is the instance type of a JavaScript
// constructor function, which returns it when called without new.
func (c *Checker) isJSInstance(t types.Type) bool {
	for _, ctor := range c.jsCtors {
		if t == types.Type(ctor.inst) {
			return true
		}
	}
	return false
}
