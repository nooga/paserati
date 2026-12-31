package checker

import (
	"github.com/nooga/paserati/pkg/parser"
	"github.com/nooga/paserati/pkg/types"
)

// A module that ends in `export = X` exports the members of the namespace X
// is merged with by name, and X itself as its default unless that namespace
// has one (postcss: `declare namespace Root { ...; export { Root_ as default }
// }`, `declare class Root extends Root_ {}`, `export = Root`). These are its
// exports while it is still being checked, for an import cycle.

// exportAssignmentIndex adds what `export = name` exports to index.
func (c *Checker) exportAssignmentIndex(name string, index map[string]earlyExport) {
	add := func(exported string, e earlyExport) {
		if _, has := index[exported]; !has {
			index[exported] = e
		}
	}
	for _, stmt := range c.program.Statements {
		ns, ok := stmt.(*parser.NamespaceDeclaration)
		if !ok || ns.AmbientModule || ns.Name == nil || ns.Name.Value != name || ns.Body == nil {
			continue
		}
		ambient := (ns.Declare || c.inDeclarationFile()) && !hasExportClause(ns.Body)
		own := map[string]earlyExport{}
		for _, inner := range ns.Body.Statements {
			exp, isExport := inner.(*parser.ExportNamedDeclaration)
			if isExport {
				inner = exp.Declaration
			}
			if inner == nil {
				continue
			}
			for _, d := range earlyDeclarationExports(inner) {
				_, d.class = inner.(*parser.ClassDeclaration)
				d.namespace = name
				own[d.local] = d
				if isExport || ambient {
					add(d.local, d)
				}
			}
		}
		for _, inner := range ns.Body.Statements {
			exp, ok := inner.(*parser.ExportNamedDeclaration)
			if !ok || exp.Declaration != nil || exp.Source != nil {
				continue
			}
			for _, spec := range exp.Specifiers {
				named, ok := spec.(*parser.ExportNamedSpecifier)
				if !ok || named.Local == nil {
					continue
				}
				e := earlyExport{local: getExportSpecName(named.Local), typeSide: exp.IsTypeOnly || named.IsTypeOnly}
				if d, ok := own[e.local]; ok {
					d.typeSide = d.typeSide || e.typeSide
					e = d
				}
				add(getExportSpecName(named.Exported), e)
			}
		}
	}
	add(exportEqualsName, earlyExport{local: name})
	add("default", earlyExport{local: name})
}

// earlyNamespaceMember is the export e, a member of the namespace an export
// assignment names. One not declared yet is a reference if it is a type or a
// class, and unknown if it is a value.
func (c *Checker) earlyNamespaceMember(e earlyExport) (types.Type, bool) {
	if ns := c.declaredNamespace(e.namespace); ns != nil {
		if t := namespaceExport(ns, e.local); t != nil {
			return t, true
		}
		if v, t := c.namespaceLocal(ns, e.local); v != nil && !e.typeSide {
			return v, true
		} else if t != nil {
			return t, true
		}
	}
	if !e.typeSide && !e.class {
		return nil, false
	}
	ref := &types.GenericTypeAliasForwardReference{AliasName: e.local, Scope: func(name string) (types.Type, bool) {
		if ns := c.declaredNamespace(e.namespace); ns != nil {
			if t := ns.LookupTypeMember(name); t != nil {
				return t, true
			}
			if _, t := c.namespaceLocal(ns, name); t != nil {
				return t, true
			}
		}
		return types.Any, true
	}}
	if e.class && !e.typeSide {
		return &types.ExportPair{Value: types.Any, Type: ref}, true
	}
	return ref, true
}

// declaredNamespace is the namespace name of the module's scope, also where a
// class or function is merged with it, or nil when it is not reached yet.
func (c *Checker) declaredNamespace(name string) *types.NamespaceType {
	if c.fileScope == nil {
		return nil
	}
	if t, found := c.fileScope.ResolveType(name); found {
		if ns, ok := t.(*types.NamespaceType); ok {
			return ns
		}
	}
	return c.fileScope.ResolveMergedNamespace(name)
}

// namespaceLocal is the value and type name declares in a body of ns, exported
// or not: a body's `export { Node as default }` is checked after its
// declarations.
func (c *Checker) namespaceLocal(ns *types.NamespaceType, name string) (value, typ types.Type) {
	for _, body := range c.namespaceBodies[ns] {
		if s, ok := body.symbols[name]; ok && value == nil && s.Type != types.Any {
			value = s.Type
		}
		if t, ok := body.typeAliases[name]; ok && typ == nil {
			typ = t
		}
	}
	return value, typ
}

// namespaceExport is the member name of ns as an export of the module whose
// `export =` names ns, or nil. A nested namespace stays one
// (React.JSX.Element) unless its value is something more, such as a merged
// function.
func namespaceExport(ns *types.NamespaceType, name string) types.Type {
	v, hasValue := ns.ValueShape.Props()[name]
	t, hasType := ns.TypeMembers[name]
	if !hasType {
		return v
	}
	if hasValue {
		if inner, isNs := t.(*types.NamespaceType); !isNs || inner.ValueShape != v {
			return v
		}
	}
	return t
}
