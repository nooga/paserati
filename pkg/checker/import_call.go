package checker

import (
	"github.com/nooga/paserati/pkg/lexer"
	"github.com/nooga/paserati/pkg/parser"
	"strings"
)

// checkImportCallGrammar mirrors tsc's checkGrammarImportCallExpression for a
// dynamic import(): the module kind decides whether the call, or a second
// argument, is allowed, and the argument list must be a specifier, optional
// attributes and no spread. Only the first problem is reported.
func (c *Checker) checkImportCallGrammar(node *parser.DynamicImportExpression) {
	if c.grammarErrorsSuppressed() {
		return
	}
	switch c.moduleKind {
	case "es6", "es2015":
		c.addErrorWithCode(node, "TS1323", "Dynamic imports are only supported when the '--module' flag is set to 'es2020', 'es2022', 'esnext', 'commonjs', 'amd', 'system', 'umd', 'node16', 'node18', 'node20', or 'nodenext'.")
		return
	case "", "node16", "node18", "node20", "nodenext", "esnext", "preserve":
		// Unset keeps the default module kind, which allows both arguments.
	default:
		if node.Options != nil {
			c.addErrorWithCode(node.Options, "TS1324", "Dynamic imports only support a second argument when the '--module' option is set to 'esnext', 'node16', 'node18', 'node20', 'nodenext', or 'preserve'.")
			return
		}
	}
	// tsc's TS1450 for a wrong argument count is a message, not an error.
	if node.Source == nil || len(node.ExtraArgs) > 0 {
		return
	}
	for _, arg := range []parser.Expression{node.Source, node.Options} {
		if spread, ok := arg.(*parser.SpreadElement); ok {
			c.addErrorWithCode(spread, "TS1325", "Argument of dynamic import cannot be spread element.")
			return
		}
	}
}

// checkDeferredImportClause mirrors tsc's checkGrammarImportClause for
// `import defer`: only a namespace binding is allowed, and only under
// --module esnext or preserve.
func (c *Checker) checkDeferredImportClause(node *parser.ImportDeclaration) {
	if !node.IsDeferred || node.ClauseToken == nil || c.grammarErrorsSuppressed() {
		return
	}
	at := &parser.Identifier{Token: node.ClauseToken}
	if len(node.Specifiers) > 0 {
		if _, ok := node.Specifiers[0].(*parser.ImportDefaultSpecifier); ok {
			c.addErrorWithCode(at, "TS18058", "Default imports are not allowed in a deferred import.")
			return
		}
	}
	for _, spec := range node.Specifiers {
		if _, ok := spec.(*parser.ImportNamedSpecifier); ok {
			c.addErrorWithCode(at, "TS18059", "Named imports are not allowed in a deferred import.")
			return
		}
	}
	c.checkDeferredModuleKind(at)
}

// checkDeferredModuleKind reports TS18060 for a deferred import under a
// --module that cannot express it. An unset --module is left alone.
func (c *Checker) checkDeferredModuleKind(node parser.Node) {
	if c.grammarErrorsSuppressed() {
		return
	}
	switch c.moduleKind {
	case "", "esnext", "preserve":
		return
	}
	c.addErrorWithCode(node, "TS18060", "Deferred imports are only supported when the '--module' flag is set to 'esnext' or 'preserve'.")
}

// checkImportAttributesModule mirrors tsc's checkImportAttributes for an
// import or export declaration with a `with` (or `assert`) clause. A
// type-only declaration may carry exactly one attribute, resolution-mode
// (TS1453, TS1463, TS1464 otherwise); with it the other rules do not apply.
// Then: TS2823 when --module cannot carry attributes, TS2880 for `assert`
// under node20 and later, TS2856 in a CommonJS file, TS2857 on a type-only
// declaration, and TS1454 for resolution-mode on a declaration that is not
// type-only.
func (c *Checker) checkImportAttributesModule(with *lexer.Token, typeOnly bool, attrs map[string]string) {
	if with == nil || c.grammarErrorsSuppressed() {
		return
	}
	at := &parser.Identifier{Token: with}
	isWith := with.Literal != "assert"
	override := ""
	if mode, ok := attrs["resolution-mode"]; ok && len(attrs) == 1 && (mode == "import" || mode == "require") {
		override = mode
	}
	if typeOnly {
		switch {
		case len(attrs) != 1:
			if isWith {
				c.addErrorWithCode(at, "TS1464", "Type import attributes should have exactly one key - 'resolution-mode' - with value 'import' or 'require'.")
			} else {
				c.addErrorWithCode(at, "TS1456", "Type import assertions should have exactly one key - `resolution-mode` - with value `import` or `require`.")
			}
		case override != "":
			return
		default:
			if _, ok := attrs["resolution-mode"]; !ok {
				if !c.attributeKeyQuoted(with) {
					// tsc names no key but a string literal (`"type"`).
					break
				}
				if isWith {
					c.addErrorWithCode(at, "TS1463", "'resolution-mode' is the only valid key for type import attributes.")
				} else {
					c.addErrorWithCode(at, "TS1455", "`resolution-mode` is the only valid key for type import assertions.")
				}
			} else {
				c.addErrorWithCode(at, "TS1453", "`resolution-mode` should be either `require` or `import`.")
			}
		}
	}
	switch c.moduleKind {
	case "":
		return
	case "esnext", "node18", "node20", "nodenext", "preserve":
	default:
		if isWith {
			c.addErrorWithCode(at, "TS2823", "Import attributes are only supported when the '--module' option is set to 'esnext', 'node18', 'node20', 'nodenext', or 'preserve'.")
		} else {
			c.addErrorWithCode(at, "TS2821", "Import assertions are only supported when the '--module' option is set to 'esnext', 'node18', 'node20', 'nodenext', or 'preserve'.")
		}
		return
	}
	if !isWith && (c.moduleKind == "node20" || c.moduleKind == "nodenext") {
		c.addErrorWithCode(at, "TS2880", "Import assertions have been replaced by import attributes. Use 'with' instead of 'assert'.")
		return
	}
	if c.moduleKind != "esnext" && c.moduleKind != "preserve" && c.inCommonJSFormat() {
		if isWith {
			c.addErrorWithCode(at, "TS2856", "Import attributes are not allowed on statements that compile to CommonJS 'require' calls.")
		} else {
			c.addErrorWithCode(at, "TS2836", "Import assertions are not allowed on statements that compile to CommonJS 'require' calls.")
		}
		return
	}
	if typeOnly {
		if isWith {
			c.addErrorWithCode(at, "TS2857", "Import attributes cannot be used with type-only imports or exports.")
		} else {
			c.addErrorWithCode(at, "TS2822", "Import assertions cannot be used with type-only imports or exports.")
		}
		return
	}
	if override != "" {
		c.addErrorWithCode(at, "TS1454", "`resolution-mode` can only be set for type-only imports.")
	}
}

// attributeKeyQuoted reports whether the first key of the attributes after
// with is a string literal, read from the source.
func (c *Checker) attributeKeyQuoted(with *lexer.Token) bool {
	if c.source == nil || with.EndPos < 0 || with.EndPos > len(c.source.Content) {
		return false
	}
	rest := strings.TrimLeft(c.source.Content[with.EndPos:], " \t\r\n")
	rest = strings.TrimLeft(strings.TrimPrefix(rest, "{"), " \t\r\n")
	return strings.HasPrefix(rest, "\"") || strings.HasPrefix(rest, "'")
}

// grammarErrorsSuppressed reports whether tsc's grammarErrorOnNode would stay
// silent: it reports nothing in a file that has parse diagnostics.
func (c *Checker) grammarErrorsSuppressed() bool {
	return c.program != nil && c.program.HasParseDiagnostics
}
