package checker

import (
	"fmt"
	"path/filepath"
	"strings"

	"github.com/nooga/paserati/pkg/errors"

	"github.com/nooga/paserati/pkg/nodemodules"
	"github.com/nooga/paserati/pkg/parser"
)

// reportUntypedModule handles an import that did not resolve to a
// declaration but names a JavaScript file (a package without typings, or a
// relative .js file without allowJs): tsc types it as any, reporting TS7016
// under noImplicitAny, instead of TS2307. It reports whether it did.
func (c *Checker) reportUntypedModule(source *parser.StringLiteral) bool {
	from := c.currentFilePath()
	if source == nil || from == "" {
		return false
	}
	path, ok := nodemodules.ResolveUntyped(source.Value, filepath.Dir(from), nodemodules.Options{Require: c.inCommonJSFormat()})
	if !ok {
		return false
	}
	if c.noImplicitAny {
		c.addErrorWithCode(source, "TS7016", fmt.Sprintf("Could not find a declaration file for module '%s'. '%s' implicitly has an 'any' type.", source.Value, filepath.ToSlash(path)))
	}
	return true
}

// SetClassicModuleResolution mirrors --moduleResolution classic, under which
// an unresolved module is TS2792 (suggesting another resolution) rather than
// TS2307.
func (c *Checker) SetClassicModuleResolution(on bool) { c.classicModuleResolution = on }

// reportModuleNotFound reports that the module spec names cannot be found.
func (c *Checker) reportModuleNotFound(at parser.Node, spec string) {
	if c.classicModuleResolution {
		c.addErrorWithCode(at, "TS2792", fmt.Sprintf("Cannot find module '%s'. Did you mean to set the 'moduleResolution' option to 'nodenext', or to add aliases to the 'paths' option?", spec))
		return
	}
	c.addErrorWithCode(at, errors.TS2307, fmt.Sprintf("Cannot find module '%s' or its corresponding type declarations.", spec))
}

// SetAllowArbitraryExtensions mirrors --allowArbitraryExtensions.
func (c *Checker) SetAllowArbitraryExtensions(on bool) { c.allowArbitraryExtensions = on }

// checkArbitraryExtension reports TS6263 for an import of a file with an
// arbitrary extension ("./styles.css") that resolved to its declaration
// file ("styles.d.css.ts") without --allowArbitraryExtensions.
func (c *Checker) checkArbitraryExtension(source *parser.StringLiteral, resolvedPath string) {
	if c.allowArbitraryExtensions || source == nil {
		return
	}
	ext := parser.ArbitraryDeclarationExtension(resolvedPath)
	if ext == "" || !strings.HasSuffix(source.Value, ext) {
		return
	}
	c.addErrorWithCode(source, "TS6263", fmt.Sprintf("Module '%s' was resolved to '%s', but '--allowArbitraryExtensions' is not set.", source.Value, filepath.Base(resolvedPath)))
}
