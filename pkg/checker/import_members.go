package checker

import (
	"fmt"
	"sort"
	"strings"

	"github.com/nooga/paserati/pkg/lexer"
	"github.com/nooga/paserati/pkg/modules"
	"github.com/nooga/paserati/pkg/parser"
)

// importsShorthandAmbient reports whether spec resolves to a shorthand
// ambient module declaration (`declare module "m";`).
func (c *Checker) importsShorthandAmbient(spec string) bool {
	if c.sharedGlobals == nil || c.moduleEnv == nil || c.moduleEnv.ModuleLoader == nil {
		return false
	}
	rec := c.moduleEnv.ModuleLoader.GetModule(spec, c.moduleEnv.ModulePath)
	if rec == nil || !strings.HasPrefix(rec.ResolvedPath, "ambient:") {
		return false
	}
	return c.sharedGlobals.isShorthandAmbient(spec)
}

// reportMissingNamedImport reports an import of a name its module does not
// export, as tsc's errorNoModuleMemberSymbol: TS2724 with a spelling
// suggestion, TS2614 when the module has a default export, TS2305 otherwise.
// A module whose exports are not all known (export=, JSON, a shorthand
// ambient module, one still being checked in a cycle) is left alone.
func (c *Checker) reportMissingNamedImport(node *parser.ImportDeclaration, spec *parser.ImportNamedSpecifier, resolved string) {
	if c.moduleEnv == nil || c.moduleEnv.ModuleLoader == nil || node.Source == nil || c.skipValidation() {
		return
	}
	src := node.Source.Value
	rec := c.moduleEnv.ModuleLoader.GetModule(resolved, c.moduleEnv.ModulePath)
	if rec == nil || rec.Exports == nil || rec.IsJSON {
		return
	}
	if isJSModulePath(rec.ResolvedPath) {
		// A JavaScript module's CommonJS exports (module.exports = ...) are
		// not all modelled.
		return
	}
	if _, ok := rec.Exports[exportEqualsName]; ok {
		return
	}
	if c.importsShorthandAmbient(src) {
		return
	}
	name := spec.Imported.Value
	if _, ok := rec.Exports[name]; ok {
		return
	}
	shown := name
	if spec.Imported.Token != nil && spec.Imported.Token.Type == lexer.STRING {
		shown = `"` + name + `"`
	}
	if spec.Imported.Token == nil || spec.Imported.Token.Type != lexer.STRING {
		candidates := make([]string, 0, len(rec.Exports))
		for n := range rec.Exports {
			candidates = append(candidates, n)
		}
		sort.Strings(candidates)
		if suggestion := getSpellingSuggestion(name, candidates); suggestion != "" {
			c.addErrorWithCode(spec.Imported, "TS2724", fmt.Sprintf("'\"%s\"' has no exported member named '%s'. Did you mean '%s'?", src, shown, suggestion))
			return
		}
	}
	if _, ok := rec.Exports["default"]; ok {
		c.addErrorWithCode(spec.Imported, "TS2614", fmt.Sprintf("Module '\"%s\"' has no exported member '%s'. Did you mean to use 'import %s from \"%s\"' instead?", src, shown, shown, src))
		return
	}
	c.addErrorWithCode(spec.Imported, "TS2305", fmt.Sprintf("Module '\"%s\"' has no exported member '%s'.", src, shown))
}

func isJSModulePath(p string) bool {
	for _, ext := range []string{".js", ".jsx", ".mjs", ".cjs"} {
		if strings.HasSuffix(strings.ToLower(p), ext) {
			return true
		}
	}
	return false
}

// withResolutionMode is the specifier a package import resolves by: spec
// itself, or spec with the resolution-mode a type-only import or an import
// type names ("pkg\x00require"), which the node_modules resolver honours.
func withResolutionMode(spec string, typeOnly bool, attrs map[string]string) string {
	mode := attrs["resolution-mode"]
	if !typeOnly || mode != "import" && mode != "require" || strings.HasPrefix(spec, ".") || strings.HasPrefix(spec, "/") {
		return spec
	}
	return spec + modules.ResolutionModeSep + mode
}
