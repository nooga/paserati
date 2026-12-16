package checker

import (
	"fmt"

	"github.com/nooga/paserati/pkg/parser"
	"github.com/nooga/paserati/pkg/types"
)

// A declaration file for a UMD library ends with `export as namespace
// Name;`: the module is also the global Name, which scripts use without an
// import. A module file using the global as a value is told to import it
// instead (TS2686), unless --allowUmdGlobalAccess.

// SetAllowUMDGlobalAccess mirrors --allowUmdGlobalAccess.
func (c *Checker) SetAllowUMDGlobalAccess(on bool) { c.allowUMDGlobalAccess = on }

// publishUMDGlobals publishes the module's UMD global, if it declares one:
// its export= entity, or the namespace of its exports.
func (c *Checker) publishUMDGlobals(program *parser.Program) {
	g := c.sharedGlobals
	if g == nil || c.moduleEnv == nil || program == nil {
		return
	}
	for _, st := range program.Statements {
		es, ok := st.(*parser.EmptyStatement)
		if !ok || es.UMDName == nil {
			continue
		}
		name := es.UMDName.Value
		exports := c.moduleEnv.GetAllExports()
		var typeSide, valueSide types.Type
		if eq, ok := exports[exportEqualsName]; ok && eq != nil {
			if ns, ok := eq.(*types.NamespaceType); ok {
				typeSide, valueSide = ns, ns.ValueShape
			} else {
				typeSide, valueSide = importedTypeAlias(eq), importedValue(eq)
				if mns := c.env.ResolveMergedNamespace(name); mns != nil {
					typeSide = mns
				}
			}
		} else {
			ns := moduleNamespace(name, exports)
			typeSide, valueSide = ns, ns.ValueShape
		}
		g.mu.Lock()
		if _, exists := g.values[name]; !exists && valueSide != nil {
			g.values[name] = valueSide
			if g.umd == nil {
				g.umd = map[string]types.Type{}
			}
			g.umd[name] = valueSide
		}
		if _, exists := g.types[name]; !exists && typeSide != nil {
			g.types[name] = typeSide
		}
		g.mu.Unlock()
	}
}

// checkUMDGlobalUse reports TS2686 for a value use of a UMD global in a
// module file.
func (c *Checker) checkUMDGlobalUse(node *parser.Identifier, t types.Type) {
	g := c.sharedGlobals
	if g == nil || !c.isModule || c.allowUMDGlobalAccess || t == nil {
		return
	}
	g.mu.Lock()
	umd, ok := g.umd[node.Value]
	g.mu.Unlock()
	if !ok || umd != t {
		return
	}
	c.addErrorWithCode(node, "TS2686", fmt.Sprintf("'%s' refers to a UMD global, but the current file is a module. Consider adding an import instead.", node.Value))
}
