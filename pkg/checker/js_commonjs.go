package checker

import (
	"github.com/nooga/paserati/pkg/modules"
	"github.com/nooga/paserati/pkg/parser"
	"github.com/nooga/paserati/pkg/types"
)

// cjsExport is one CommonJS export assignment of a JavaScript file:
// `exports.name = value` or `module.exports.name = value` (name set), or
// `module.exports = value` (whole set).
type cjsExport struct {
	name  string
	whole bool
	// member is set for `exports.name.member = value`.
	member string
	// viaModule is set for `module.exports.name = value`.
	viaModule bool
	value     parser.Expression
}

// exportTargetViaModule reports whether a CommonJS export target is spelled
// through `module` (`module.exports.x`, `module["exports"]["x"]`).
func exportTargetViaModule(left parser.Expression) bool {
	switch l := left.(type) {
	case *parser.MemberExpression:
		return isModuleExportsAccess(l.Object)
	case *parser.IndexExpression:
		return isModuleExportsAccess(l.Left)
	}
	return false
}

// commonJSExportTarget classifies the left side of an assignment as a CommonJS
// export: `exports.x`, `module.exports.x` (the named export x) or
// `module.exports` (the whole export). Names are left alone when `exports` or
// `module` is not the file's own CommonJS binding.
func commonJSExportTarget(left parser.Expression) (name string, whole, ok bool) {
	var obj parser.Expression
	switch l := left.(type) {
	case *parser.MemberExpression:
		prop, isIdent := l.Property.(*parser.Identifier)
		if !isIdent {
			return "", false, false
		}
		name, obj = prop.Value, l.Object
	case *parser.IndexExpression:
		lit, isStr := l.Index.(*parser.StringLiteral)
		if !isStr {
			return "", false, false
		}
		name, obj = lit.Value, l.Left
	default:
		return "", false, false
	}
	switch {
	case isIdentifierNamed(obj, "exports"):
		return name, false, true
	case isIdentifierNamed(obj, "module") && name == "exports":
		return "", true, true
	}
	if isModuleExportsAccess(obj) {
		return name, false, true
	}
	return "", false, false
}

func isIdentifierNamed(e parser.Expression, name string) bool {
	id, ok := e.(*parser.Identifier)
	return ok && id.Value == name
}

// isModuleExportsAccess matches `module.exports` and `module["exports"]`.
func isModuleExportsAccess(e parser.Expression) bool {
	switch m := e.(type) {
	case *parser.MemberExpression:
		p, ok := m.Property.(*parser.Identifier)
		return ok && p.Value == "exports" && isIdentifierNamed(m.Object, "module")
	case *parser.IndexExpression:
		l, ok := m.Index.(*parser.StringLiteral)
		return ok && l.Value == "exports" && isIdentifierNamed(m.Left, "module")
	}
	return false
}

// isCommonJSModuleProgram reports whether a JavaScript program is a CommonJS
// module in tsc's sense: it has no ES module syntax and assigns to
// `exports.x`, `module.exports` (or their element-access forms) or calls
// `require("...")`.
func isCommonJSModuleProgram(program *parser.Program) bool {
	if program == nil || program.Source == nil || !parser.IsJavaScriptName(program.Source.Name) || programHasModuleSyntax(program) {
		return false
	}
	found := false
	forEachDescendant(program, func(n parser.Node) {
		if found {
			return
		}
		switch d := n.(type) {
		case *parser.AssignmentExpression:
			if d.Operator != "=" {
				return
			}
			if _, _, ok := commonJSExportTarget(d.Left); ok {
				found = true
			} else if m, isMember := d.Left.(*parser.MemberExpression); isMember {
				if _, whole, ok := commonJSExportTarget(m.Object); ok && !whole {
					found = true
				}
			}
		case *parser.CallExpression:
			if isIdentifierNamed(d.Function, "require") && len(d.Arguments) > 0 {
				if _, ok := d.Arguments[0].(*parser.StringLiteral); ok {
					found = true
				}
			}
		}
	})
	return found
}

// cjsOwnScope reports whether a CommonJS file's top-level declarations are
// module-scoped here. FIXME: a file that aliases its exports
// (`var m = module.exports = v`) stays in the shared global scope, since
// assignments to the alias declare members of the exports, which are not
// modelled.
func cjsOwnScope(program *parser.Program) bool {
	if !isCommonJSModuleProgram(program) {
		return false
	}
	aliased := false
	forEachDescendant(program, func(n parser.Node) {
		switch d := n.(type) {
		case *parser.VarStatement:
			aliased = aliased || declaresExportsAlias(d.Declarations)
		case *parser.LetStatement:
			aliased = aliased || declaresExportsAlias(d.Declarations)
		case *parser.ConstStatement:
			aliased = aliased || declaresExportsAlias(d.Declarations)
		}
	})
	return !aliased
}

// collectCommonJSExports finds the CommonJS export assignments of a JavaScript
// program, outside nested functions: tsc's binder turns them into the file's
// module.exports declarations.
func (c *Checker) collectCommonJSExports(program *parser.Program) {
	c.cjsExports = nil
	if !c.jsSource || !isCommonJSModuleProgram(program) {
		return
	}
	aliased := false
	var walk func(n parser.Node)
	walk = func(n parser.Node) {
		switch d := n.(type) {
		case *parser.FunctionLiteral, *parser.ClassDeclaration, *parser.ClassExpression, *parser.ArrowFunctionLiteral:
			return
		case *parser.VarStatement:
			aliased = aliased || declaresExportsAlias(d.Declarations)
		case *parser.LetStatement:
			aliased = aliased || declaresExportsAlias(d.Declarations)
		case *parser.ConstStatement:
			aliased = aliased || declaresExportsAlias(d.Declarations)
		case *parser.ExpressionStatement:
			if as, ok := d.Expression.(*parser.AssignmentExpression); ok && as.Operator == "=" {
				if name, whole, ok := commonJSExportTarget(as.Left); ok {
					c.cjsExports = append(c.cjsExports, cjsExport{name: name, whole: whole, value: as.Value, viaModule: exportTargetViaModule(as.Left)})
				} else if m, isMember := as.Left.(*parser.MemberExpression); isMember {
					// `exports.ns.member = v` adds a member to the export ns.
					if prop, isIdent := m.Property.(*parser.Identifier); isIdent {
						if name, whole, ok := commonJSExportTarget(m.Object); ok && !whole {
							c.cjsExports = append(c.cjsExports, cjsExport{name: name, member: prop.Value, value: as.Value})
						}
					}
				}
			}
			return
		}
		forEachChildInScope(n, walk)
	}
	walk(program)
	if aliased {
		// FIXME: `var m = module.exports = v` makes assignments to m
		// declarations of the exports too; they are not collected, so the
		// exports are left unknown (any) rather than incomplete.
		c.cjsExports = nil
	}
	c.cjsExportsObj = nil
	if c.cjsTypedExports(program) {
		// The file's own `exports` is an object that `exports.x = v`
		// assignments extend, like an expando; reading a name no assignment
		// declares is TS2339.
		c.cjsExportsObj = types.NewObjectType()
		names := map[string]bool{}
		for _, e := range c.cjsExports {
			names[e.name] = true
		}
		if c.expandoNames == nil {
			c.expandoNames = map[string]map[string]bool{}
		}
		c.expandoNames["exports"] = names
	}
}

// cjsTypedExports reports whether the file's `exports` can be modelled as an
// object of its `exports.x = v` assignments: every export assignment is of
// that form (no `module.exports`, no nested member), and `exports` is never
// reassigned or declared by the file.
// FIXME: `exports` in the other cases stays any.
func (c *Checker) cjsTypedExports(program *parser.Program) bool {
	if len(c.cjsExports) == 0 {
		return false
	}
	seen := map[string]bool{}
	for _, e := range c.cjsExports {
		if e.whole || e.member != "" || e.viaModule || seen[e.name] {
			// FIXME: a name assigned more than once has the union of its
			// assignments for a type, narrowed by flow at each read.
			return false
		}
		seen[e.name] = true
	}
	ok := true
	forEachDescendant(program, func(n parser.Node) {
		switch d := n.(type) {
		case *parser.AssignmentExpression:
			if isIdentifierNamed(d.Left, "exports") {
				ok = false
			}
		case *parser.VarStatement:
			ok = ok && !declaresName(d.Declarations, "exports")
		case *parser.LetStatement:
			ok = ok && !declaresName(d.Declarations, "exports")
		case *parser.ConstStatement:
			ok = ok && !declaresName(d.Declarations, "exports")
		case *parser.FunctionLiteral:
			for _, p := range d.Parameters {
				if p != nil && p.Name != nil && p.Name.Value == "exports" {
					ok = false
				}
			}
		}
	})
	return ok
}

func declaresName(decls []*parser.VarDeclarator, name string) bool {
	for _, d := range decls {
		if d != nil && d.Name != nil && d.Name.Value == name {
			return true
		}
	}
	return false
}

// declaresExportsAlias reports whether a declaration list binds a name to
// `module.exports`, `exports` or an assignment to one of them.
func declaresExportsAlias(decls []*parser.VarDeclarator) bool {
	for _, d := range decls {
		if d == nil || d.Value == nil {
			continue
		}
		v := d.Value
		if as, ok := v.(*parser.AssignmentExpression); ok {
			if _, whole, ok := commonJSExportTarget(as.Left); ok && whole {
				return true
			}
		}
		if isIdentifierNamed(v, "exports") || isModuleExportsAccess(v) {
			return true
		}
	}
	return false
}

// publishCommonJSExports records the file's CommonJS exports on its module
// environment once the file is checked, so that require("./file") and
// imports of the file see them. `module.exports = v` is the module's `export=`
// entity; the named assignments are its members (or the properties of an
// object `v`).
func (c *Checker) publishCommonJSExports() {
	if len(c.cjsExports) == 0 || c.moduleEnv == nil {
		return
	}
	valueType := func(e parser.Expression) types.Type {
		t := e.GetComputedType()
		if t == nil {
			return types.Any
		}
		return c.rel.DeeplyWidenType(t)
	}
	var whole types.Type
	for _, e := range c.cjsExports {
		if e.whole {
			whole = valueType(e.value)
		}
	}
	named := map[string]types.Type{}
	var order []string
	for _, e := range c.cjsExports {
		if e.whole || e.member != "" {
			continue
		}
		t := valueType(e.value)
		if c.cjsExportsObj != nil {
			if declared, ok := c.cjsExportsObj.Props()[e.name]; ok && declared != nil {
				t = declared // the union of the name's assignments
			}
		}
		if _, seen := named[e.name]; !seen {
			order = append(order, e.name)
		}
		named[e.name] = t
	}
	for _, e := range c.cjsExports {
		if e.member == "" {
			continue
		}
		// `exports.ns.member = v` extends the object assigned to ns.
		if ns, ok := named[e.name].(*types.ObjectType); ok {
			setExpandoProperty(ns, e.member, valueType(e.value))
		}
	}
	if whole != nil {
		if obj, ok := whole.(*types.ObjectType); ok {
			if obj.IsCallable() || obj.IsClassConstructor() {
				// `module.exports.x = v` on a function or class adds a
				// property to it, as an expando does.
				for _, name := range order {
					setExpandoProperty(obj, name, named[name])
				}
			} else if len(order) > 0 {
				merged := types.NewObjectType()
				for name, t := range obj.Props() {
					merged.WithProperty(name, t)
				}
				for _, name := range order {
					merged.WithProperty(name, named[name])
				}
				whole = merged
			}
			order = nil
		}
		c.moduleEnv.DefineExport(exportEqualsName, exportEqualsName, whole, nil)
	}
	for _, name := range order {
		c.moduleEnv.DefineExport(name, name, named[name], nil)
	}
}

// commonJSRequireType is the type of `require("spec")` in a JavaScript file:
// the module's `module.exports`, or its namespace when it has no export=.
// It is nil when the call is not such a require or the module's exports are
// not known (the call is then any).
func (c *Checker) commonJSRequireType(node *parser.CallExpression) types.Type {
	if !c.jsSource || c.moduleLoader == nil || len(node.Arguments) != 1 {
		return nil
	}
	id, ok := node.Function.(*parser.Identifier)
	if !ok || id.Value != "require" || !c.cjsRequireBound {
		return nil
	}
	lit, ok := node.Arguments[0].(*parser.StringLiteral)
	if !ok {
		return nil
	}
	if t, _, found := c.env.Resolve("require"); !found || t != types.Any {
		return nil
	}
	from := ""
	if c.moduleEnv != nil {
		from = c.moduleEnv.ModulePath
	} else if c.source != nil {
		from = c.source.Path
	}
	loaded, err := c.moduleLoader.LoadModule(lit.Value, from)
	if err != nil {
		return nil
	}
	rec, ok := loaded.(*modules.ModuleRecord)
	if !ok || rec.Exports == nil || rec.IsJSON || !isJSModulePath(rec.ResolvedPath) {
		return nil
	}
	if len(rec.Exports) == 0 {
		return nil
	}
	if eq, ok := rec.Exports[exportEqualsName]; ok {
		return importedValue(eq)
	}
	obj := types.NewObjectType()
	for name, t := range rec.Exports {
		obj.WithProperty(name, importedValue(t))
	}
	return obj
}
