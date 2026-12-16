package checker

import (
	"fmt"
	"path/filepath"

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
