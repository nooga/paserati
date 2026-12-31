package checker

import (
	"fmt"
	"github.com/nooga/paserati/pkg/nodemodules"

	"github.com/nooga/paserati/pkg/errors"
	"github.com/nooga/paserati/pkg/modules"
	"github.com/nooga/paserati/pkg/parser"
	"github.com/nooga/paserati/pkg/types"
)

// exportEqualsName is the export a module's `export = X` is recorded under.
const exportEqualsName = "export="

// checkImportEqualsDeclaration binds `import x = require("m")` and
// `import x = N.M`, returning the bound type and value sides (nil when the
// name has none) so a namespace body can publish an exported alias.
func (c *Checker) checkImportEqualsDeclaration(node *parser.ImportEqualsDeclaration) (types.Type, types.Type) {
	if node == nil || node.Name == nil {
		return nil, nil
	}
	name := node.Name.Value
	if node.Require != nil {
		c.checkImportEqualsModule(node)
		return c.bindRequireImport(node, name)
	}

	// An entity alias names both sides of the entity: its type meaning and,
	// when it has one, its value.
	var typeSide, valueSide types.Type
	switch e := node.Entity.(type) {
	case *parser.Identifier:
		if t, found := c.env.ResolveType(e.Value); found {
			typeSide = t
		}
		if t, _, found := c.env.Resolve(e.Value); found {
			valueSide = t
		}
	case *parser.MemberExpression:
		typeSide = c.resolveQualifiedTypeQuietly(e)
		valueSide = c.resolveQualifiedValueQuietly(e)
		if prop, ok := e.Property.(*parser.Identifier); ok && valueSide == nil && c.declaresLaterValue(e.Object, prop.Value) {
			// The body of the namespace, checked after its types, gives the
			// variable its type.
			valueSide = types.Any
			env := c.env
			c.lateAliases = append(c.lateAliases, func() {
				if t := c.resolveQualifiedValueQuietly(e); t != nil && !node.IsTypeOnly {
					env.Update(name, t)
				}
			})
		}
	}
	if typeSide == nil && valueSide == nil {
		// tsc resolves the left of a qualified entity with namespace meaning:
		// an unknown leftmost name is TS2503 there.
		// So is a bare identifier entity (getSymbolOfPartOfRightHandSideOfImportEquals).
		if left := leftmostIdentifier(node.Entity); left != nil && !c.nameResolvesAnywhere(left.Value) {
			c.addCannotFindNamespaceError(left, c.env, left.Value)
			return nil, nil
		}
		c.addErrorWithCode(node.Entity, errors.TS2304, fmt.Sprintf("Cannot find name '%s'.", node.Entity.String()))
		return nil, nil
	}
	if id, ok := node.Entity.(*parser.Identifier); ok {
		c.reportTypeUsedAsNamespace(id, typeSide, valueSide)
	}
	if typeSide != nil {
		c.env.DefineTypeAlias(name, typeSide)
	}
	if valueSide != nil && !node.IsTypeOnly {
		if !c.env.Define(name, valueSide, true) {
			c.env.Update(name, valueSide)
		}
	}
	if node.IsExported && c.IsModuleMode() && c.namespaceBodyDepth == 0 {
		exported := valueSide
		if ns, ok := typeSide.(*types.NamespaceType); ok || exported == nil {
			exported = typeSide
			_ = ns
		}
		c.moduleEnv.DefineExport(name, name, exported, nil)
	}
	return typeSide, valueSide
}

// bindRequireImport binds `import x = require("m")`: the module's `export =`
// entity when it has one, else its namespace.
func (c *Checker) bindRequireImport(node *parser.ImportEqualsDeclaration, name string) (types.Type, types.Type) {
	spec := node.Require.Value
	c.env.recordRequireAlias(name, spec)
	var rec *modules.ModuleRecord
	if c.moduleLoader != nil {
		from := ""
		if c.moduleEnv != nil {
			from = c.moduleEnv.ModulePath
		} else if c.source != nil {
			from = c.source.Path
		}
		if loaded, err := c.moduleLoader.LoadModule(spec, from); err == nil {
			rec, _ = loaded.(*modules.ModuleRecord)
			c.checkNodeRequireFormat(node.Require, loaded, true)
		}
	}
	if rec == nil {
		if !c.reportUntypedModule(node.Require) {
			c.reportModuleNotFound(node.Require, spec)
		}
		c.env.DefineTypeAlias(name, types.Any)
		if !node.IsTypeOnly {
			c.env.Define(name, types.Any, true)
		}
		return types.Any, types.Any
	}
	if !c.IsModuleMode() {
		ns := moduleNamespace(name, rec.Exports)
		c.env.DefineTypeAlias(name, ns)
		if !node.IsTypeOnly {
			c.env.Define(name, ns.ValueShape, true)
		}
		return ns, ns.ValueShape
	}
	exports := rec.Exports
	if exports == nil && c.moduleEnv.declareEarly(rec) {
		exports = c.moduleEnv.earlyExportsOf(rec) // an import cycle
	}
	if _, ok := exports[exportEqualsName]; ok {
		c.processImportBinding(name, spec, exportEqualsName, ImportNamed, node.IsTypeOnly)
		if t, _ := c.env.ResolveType(name); !isNamespaceType(t) {
			// export= of a class or function merged with a namespace: the
			// module's other exports are that namespace's members (x.T).
			members := make(map[string]types.Type, len(exports))
			for member, t := range exports {
				if member != exportEqualsName && (member != "default" || !sameExport(t, exports[exportEqualsName])) {
					members[member] = t
				}
			}
			if len(members) > 0 {
				c.env.recordMergedNamespace(name, moduleNamespace(name, members))
			}
		}
	} else {
		c.processImportBinding(name, spec, "*", ImportNamespace, node.IsTypeOnly)
	}
	typeSide, _ := c.env.ResolveType(name)
	valueSide, _, _ := c.env.Resolve(name)
	return typeSide, valueSide
}

// sameExport reports whether a and b, exports of one module, are one entity:
// the default of a module with an export assignment is the assigned entity
// unless its namespace has a default of its own.
func sameExport(a, b types.Type) bool {
	if a == b {
		return true
	}
	pa, okA := a.(*types.ExportPair)
	pb, okB := b.(*types.ExportPair)
	if !okA || !okB {
		return false
	}
	ra, okA := pa.Type.(*types.GenericTypeAliasForwardReference)
	rb, okB := pb.Type.(*types.GenericTypeAliasForwardReference)
	return okA && okB && ra.AliasName == rb.AliasName
}

// resolveQualifiedTypeQuietly resolves N.M to the type it names, or nil,
// without reporting.
func (c *Checker) resolveQualifiedTypeQuietly(e *parser.MemberExpression) types.Type {
	prop, ok := e.Property.(*parser.Identifier)
	if !ok {
		return nil
	}
	var container types.Type
	switch obj := e.Object.(type) {
	case *parser.Identifier:
		container, _ = c.env.ResolveType(obj.Value)
		if _, isNs := container.(*types.NamespaceType); !isNs {
			if ns := c.env.ResolveMergedNamespace(obj.Value); ns != nil {
				container = ns
			}
		}
	case *parser.MemberExpression:
		container = c.resolveQualifiedTypeQuietly(obj)
	}
	if container == types.Any {
		return container
	}
	if ns, ok := container.(*types.NamespaceType); ok {
		if m := c.namespaceMember(ns, prop.Value); m != nil {
			return m
		}
	}
	return nil
}

// resolveQualifiedValueQuietly resolves the value N.M (globalThis.atob), or
// nil, without reporting.
func (c *Checker) resolveQualifiedValueQuietly(e *parser.MemberExpression) types.Type {
	prop, ok := e.Property.(*parser.Identifier)
	if !ok {
		return nil
	}
	var container types.Type
	switch obj := e.Object.(type) {
	case *parser.Identifier:
		if obj.Value == "globalThis" {
			if t, _, found := c.env.Resolve(prop.Value); found {
				return t
			}
			return nil
		}
		container, _, _ = c.env.Resolve(obj.Value)
	case *parser.MemberExpression:
		container = c.resolveQualifiedValueQuietly(obj)
	}
	if container == nil || container == types.Any {
		return container // of an unresolved module, reported where it is imported
	}
	if obj, ok := container.(*types.ObjectType); ok {
		if t := obj.GetEffectiveProperties()[prop.Value]; t != nil {
			return t
		}
	}
	if t := c.rel.GetPropertyType(container, prop.Value, false); t != nil && t != types.Any && t != types.Never {
		return t
	}
	return nil
}

// checkExportAssignment records `export = X` as the module's whole export:
// under "export=" (for `import x = require`) and "default" (an ES default
// import of a CommonJS module, as with esModuleInterop). The members of a
// namespace X are also exported by name, so `import { Router } from
// "express"` works.
func (c *Checker) checkExportAssignment(node *parser.ExportAssignment) {
	if node == nil || node.Expression == nil {
		return
	}
	c.checkExportAssignmentModule(node)
	var entity types.Type
	var ns *types.NamespaceType
	if id, ok := node.Expression.(*parser.Identifier); ok {
		if t, found := c.env.ResolveType(id.Value); found {
			ns, _ = t.(*types.NamespaceType)
			entity = t
		}
		if ns == nil {
			if t, _, found := c.env.Resolve(id.Value); found {
				entity = t
			}
			// A class or function merged with a namespace exports the
			// namespace's members too.
			ns = c.env.ResolveMergedNamespace(id.Value)
		}
		if entity == nil {
			c.addCannotFindNameError(id, c.env, id.Value)
			return
		}
	} else {
		c.visit(node.Expression)
		entity = node.Expression.GetComputedType()
	}
	if entity == nil || !c.IsModuleMode() {
		return
	}
	c.moduleEnv.DefineExport(exportEqualsName, exportEqualsName, entity, nil)
	if _, has := c.moduleEnv.GetExportedType("default"); !has {
		c.moduleEnv.DefineExport("default", "default", entity, nil)
	}
	if ns == nil {
		return
	}
	for name := range ns.TypeMembers {
		c.moduleEnv.DefineExport(name, name, namespaceExport(ns, name), nil)
	}
	for name := range ns.ValueShape.Props() {
		if _, done := ns.TypeMembers[name]; !done {
			c.moduleEnv.DefineExport(name, name, namespaceExport(ns, name), nil)
		}
	}
}

func isNamespaceType(t types.Type) bool {
	_, ok := t.(*types.NamespaceType)
	return ok
}

// nameResolvesAnywhere reports whether name is bound in any meaning.
func (c *Checker) nameResolvesAnywhere(name string) bool {
	if _, ok := c.env.ResolveType(name); ok {
		return true
	}
	if _, _, ok := c.env.Resolve(name); ok {
		return true
	}
	return c.env.ResolveMergedNamespace(name) != nil
}

// reportTypeUsedAsNamespace reports TS2702 for an import alias whose entity is
// a class, interface or type alias and not a namespace: tsc resolves the
// entity with namespace meaning (checkAndReportErrorForUsingTypeAsNamespace).
// FIXME: a plain variable entity is TS2503 in tsc; imports are bound like
// variables here, so it is not reported.
func (c *Checker) reportTypeUsedAsNamespace(id *parser.Identifier, typeSide, valueSide types.Type) {
	if c.env.ResolveMergedNamespace(id.Value) != nil {
		return
	}
	if _, isNs := typeSide.(*types.NamespaceType); isNs {
		return
	}
	isClass := valueSide != nil && c.env.ResolveBindingKind(id.Value) == BindingClass
	typeOnly := valueSide == nil && typeSide != nil
	if !isClass && !typeOnly {
		return
	}
	c.addErrorWithCode(id, "TS2702", fmt.Sprintf("'%s' only refers to a type, but is being used as a namespace here.", id.Value))
}

// effectiveModuleKind is --module, or when unset (and the target is known)
// tsc's default for the target: esnext, es2022, es2020, es2015 or commonjs.
func (c *Checker) effectiveModuleKind() string {
	if c.moduleKind != "" || c.targetYear == 0 {
		return c.moduleKind
	}
	switch y := c.targetYear; {
	case y >= 9999:
		return "esnext"
	case y >= 2022:
		return "es2022"
	case y >= 2020:
		return "es2020"
	case y >= 2015:
		return "es2015"
	}
	return "commonjs"
}

// esModuleKind reports whether kind is one of ES2015 to ESNext.
func esModuleKind(kind string) bool {
	switch kind {
	case "es6", "es2015", "es2020", "es2022", "esnext":
		return true
	}
	return false
}

// checkExportAssignmentModule reports TS1203 for `export =` that will be
// emitted as an ECMAScript module (tsc's checkExportAssignment): under an
// ECMAScript --module, or a node one in a file of ECMAScript format; an
// ambient one only in an ECMAScript-format file.
func (c *Checker) checkExportAssignmentModule(node *parser.ExportAssignment) {
	kind := c.effectiveModuleKind()
	node16 := kind == "node16" || kind == "node18" || kind == "node20" || kind == "nodenext"
	if !esModuleKind(kind) && !node16 || c.grammarErrorsSuppressed() {
		return
	}
	path := c.currentFilePath()
	esmFormat := c.nodeModuleResolution && path != "" && nodemodules.IsESMFile(path)
	cjsFormat := c.inCommonJSFormat()
	if c.inDeclarationFile() || c.inAmbientNamespace {
		if !esmFormat {
			return
		}
	} else if cjsFormat {
		return
	}
	c.addErrorWithCode(node, "TS1203", "Export assignment cannot be used when targeting ECMAScript modules. Consider using 'export default' or another module format instead.")
}

// checkImportEqualsModule reports TS1202 for `import x = require("m")` under
// an ECMAScript --module (ES2015 to ESNext), which cannot emit it.
func (c *Checker) checkImportEqualsModule(node *parser.ImportEqualsDeclaration) {
	if node.Require == nil || node.IsTypeOnly || !esModuleKind(c.effectiveModuleKind()) || c.inDeclarationFile() || c.inAmbientNamespace || c.grammarErrorsSuppressed() {
		return
	}
	c.addErrorWithCode(node, "TS1202", "Import assignment cannot be used when targeting ECMAScript modules. Consider using 'import * as ns from \"mod\"', 'import {a} from \"mod\"', 'import d from \"mod\"', or another module format instead.")
}
