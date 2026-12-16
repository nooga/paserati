package checker

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"github.com/nooga/paserati/pkg/modules"
	"github.com/nooga/paserati/pkg/nodemodules"
	"github.com/nooga/paserati/pkg/parser"
)

// SetNodeModuleResolution turns on node16/nodenext import rules: a file's
// format (CommonJS or ECMAScript) follows its extension and package.json
// "type", a CommonJS file cannot import an ECMAScript module (TS1479), and an
// ECMAScript file needs explicit extensions on relative imports (TS2834).
//
// requireESMError is whether require of an ECMAScript module is an error,
// which module node16 and node18 report and node20 and nodenext allow.
func (c *Checker) SetNodeModuleResolution(on, requireESMError bool) {
	c.nodeModuleResolution, c.nodeRequireESMError = on, requireESMError
}

// checkNodeImportExtension reports a relative import without a file
// extension in an ECMAScript file (or a dynamic import, which always uses the
// ECMAScript resolver), which does not resolve under node16 rules. It
// reports whether it did; the report replaces TS2307.
func (c *Checker) checkNodeImportExtension(source *parser.StringLiteral, dynamic bool) bool {
	spec := source.Value
	if !c.nodeModuleResolution || !(strings.HasPrefix(spec, "./") || strings.HasPrefix(spec, "../")) {
		return false
	}
	from := c.currentFilePath()
	// Any extension counts as explicit (tsc's hasExtension): "./styles.css"
	// may name a declaration file "styles.d.css.ts".
	if from == "" || !(dynamic || nodemodules.IsESMFile(from)) || filepath.Ext(spec) != "" && !strings.HasSuffix(spec, "/") {
		return false
	}
	if strings.HasSuffix(spec, "/") {
		c.reportModuleNotFound(source, spec)
		return true
	}
	const msg = "Relative import paths need explicit file extensions in ECMAScript imports when '--moduleResolution' is 'node16' or 'nodenext'."
	if suggest, ok := suggestedExtension(from, spec); ok {
		c.addErrorWithCode(source, "TS2835", msg+fmt.Sprintf(" Did you mean '%s'?", suggest))
	} else {
		c.addErrorWithCode(source, "TS2834", msg+" Consider adding an extension to the import path.")
	}
	return true
}

// suggestedExtension is the specifier an ECMAScript file would write for the
// file that spec names once the importing file's extension rules add an
// extension: .ts reads as .js, .mts as .mjs, .cts as .cjs. A directory index
// is no suggestion.
func suggestedExtension(from, spec string) (string, bool) {
	var exts [][2]string
	switch strings.ToLower(filepath.Ext(from)) {
	case ".mts":
		exts = [][2]string{{".mts", ".mjs"}, {".d.mts", ".mjs"}}
	case ".cts":
		exts = [][2]string{{".cts", ".cjs"}, {".d.cts", ".cjs"}}
	default:
		exts = [][2]string{{".ts", ".js"}, {".tsx", ".js"}, {".d.ts", ".js"}}
	}
	base := filepath.Join(filepath.Dir(from), filepath.FromSlash(spec))
	for _, e := range exts {
		if info, err := os.Stat(base + e[0]); err == nil && !info.IsDir() {
			return spec + e[1], true
		}
	}
	return "", false
}

// checkNodeImportFormat reports TS1479 when a CommonJS file imports an
// ECMAScript module, which would be a require call.
func (c *Checker) checkNodeImportFormat(source *parser.StringLiteral, loaded interface{}) {
	c.checkNodeRequireFormat(source, loaded, false)
}

// checkNodeRequireFormat is checkNodeImportFormat; importEquals marks
// `import x = require("m")`, a require call in any file, which is TS1471
// for an ECMAScript module.
func (c *Checker) checkNodeRequireFormat(source *parser.StringLiteral, loaded interface{}, importEquals bool) {
	if !c.nodeModuleResolution || !c.nodeRequireESMError {
		return
	}
	rec, _ := loaded.(*modules.ModuleRecord)
	from := c.currentFilePath()
	if rec == nil || from == "" || strings.HasPrefix(rec.ResolvedPath, "ambient:") || strings.EqualFold(filepath.Ext(rec.ResolvedPath), ".json") {
		return
	}
	if !nodemodules.IsESMFile(rec.ResolvedPath) {
		return
	}
	if importEquals {
		c.addErrorWithCode(source, "TS1471", fmt.Sprintf("Module '%s' cannot be imported using this construct. The specifier only resolves to an ES module, which cannot be imported with 'require'. Use an ECMAScript import instead.", source.Value))
		return
	}
	if nodemodules.IsESMFile(from) {
		return
	}
	c.addErrorWithCode(source, "TS1479", fmt.Sprintf("The current file is a CommonJS module whose imports will produce 'require' calls; however, the referenced file is an ECMAScript module and cannot be imported with 'require'. Consider writing a dynamic 'import(\"%s\")' call instead.", source.Value))
}

// checkDynamicImportSpecifier resolves the specifier of `import("x")` and
// reports what does not resolve, as an ECMAScript import: TS2307, or TS2834
// and TS2835 for a relative path without extension.
func (c *Checker) checkDynamicImportSpecifier(source *parser.StringLiteral) {
	if c.moduleLoader == nil || c.isSelfModule(source.Value) {
		return
	}
	if c.checkNodeImportExtension(source, true) {
		return
	}
	if _, err := c.moduleLoader.LoadModule(source.Value, c.currentFilePath()); err != nil && !c.reportUntypedModule(source) {
		c.reportModuleNotFound(source, source.Value)
	}
}

// inCommonJSFormat reports whether node16-style module resolution is on and
// the file being checked will build into CommonJS output (tsc's
// impliedNodeFormat === CommonJS).
func (c *Checker) inCommonJSFormat() bool {
	if !c.nodeModuleResolution {
		return false
	}
	path := c.currentFilePath()
	return path != "" && !nodemodules.IsESMFile(path)
}

// checkTopLevelAwaitFormat reports TS1309 for a top-level await (or
// for-await) in a module file that builds into CommonJS output. at is the
// node whose first token is the await keyword.
func (c *Checker) checkTopLevelAwaitFormat(at parser.Node) {
	if c.functionNestingDepth != 0 || !c.isModule || !c.inCommonJSFormat() {
		return
	}
	c.addErrorWithCode(at, "TS1309", "The current file is a CommonJS module and cannot use 'await' at the top level.")
}

// checkForAwaitFormat is checkTopLevelAwaitFormat for `for await`, whose
// diagnostic sits on the await keyword after the for token.
func (c *Checker) checkForAwaitFormat(node *parser.ForOfStatement) {
	if c.functionNestingDepth != 0 || !c.isModule || !c.inCommonJSFormat() || node.Token == nil || c.source == nil {
		return
	}
	content := c.source.Content
	pos := node.Token.EndPos
	for pos < len(content) && strings.ContainsRune(" \t\r\n", rune(content[pos])) {
		pos++
	}
	if !strings.HasPrefix(content[pos:], "await") {
		return
	}
	tok := *node.Token
	tok.Column += pos - node.Token.StartPos
	tok.StartPos, tok.EndPos = pos, pos+len("await")
	c.addErrorWithCode(&parser.AwaitExpression{Token: &tok}, "TS1309", "The current file is a CommonJS module and cannot use 'await' at the top level.")
}

// checkImportMetaFormat reports TS1470 for import.meta in a file that builds
// into CommonJS output.
func (c *Checker) checkImportMetaFormat(node *parser.ImportMetaExpression) {
	if c.inCommonJSFormat() {
		c.addErrorWithCode(node, "TS1470", "The 'import.meta' meta-property is not allowed in files which will build into CommonJS output.")
	}
}
