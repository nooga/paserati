package checker

import (
	"fmt"
	"regexp"
	"strings"

	"github.com/nooga/paserati/pkg/parser"
)

// JSXOptions are tsc's JSX compiler options.
type JSXOptions struct {
	// Mode is --jsx: "preserve", "react", "react-native", "react-jsx",
	// "react-jsxdev", or "" when unset.
	Mode            string
	Factory         string // --jsxFactory
	FragmentFactory string // --jsxFragmentFactory
	ImportSource    string // --jsxImportSource
	ReactNamespace  string // --reactNamespace
}

// SetJSXOptions sets the JSX compiler options.
func (c *Checker) SetJSXOptions(o JSXOptions) { c.jsxOptions = o }

// jsxFileState is what the file's JSX pragmas say, and what has been
// reported once per file.
type jsxFileState struct {
	factory, fragment, importSource, runtime string
	// runtimeChecked: the automatic runtime's module has been resolved;
	// runtimeOK whether it resolved.
	runtimeChecked, runtimeOK bool
}

var jsxPragma = regexp.MustCompile(`@(jsx|jsxfrag|jsximportsource|jsxruntime)\s+([^\s*]+)`)

// jsxFile reads the JSX pragmas (`/** @jsx h */`, @jsxFrag, @jsxImportSource,
// @jsxRuntime) of the file's leading multi-line comments, once.
func (c *Checker) jsxFile() *jsxFileState {
	if c.jsxState != nil {
		return c.jsxState
	}
	st := &jsxFileState{}
	c.jsxState = st
	if c.source == nil {
		return st
	}
	text := c.source.Content
	for {
		text = strings.TrimLeft(text, " \t\r\n\ufeff")
		if strings.HasPrefix(text, "#!") || strings.HasPrefix(text, "//") {
			if i := strings.IndexByte(text, '\n'); i >= 0 {
				text = text[i+1:]
				continue
			}
			break
		}
		if !strings.HasPrefix(text, "/*") {
			break
		}
		end := strings.Index(text, "*/")
		if end < 0 {
			break
		}
		for _, m := range jsxPragma.FindAllStringSubmatch(strings.ToLower(text[:end]), -1) {
			// Keep the factory's case: find it again in the original text.
			val := m[2]
			if i := strings.Index(strings.ToLower(text[:end]), m[0]); i >= 0 {
				val = text[i+len(m[0])-len(m[2]) : i+len(m[0])]
			}
			switch m[1] {
			case "jsx":
				if st.factory == "" {
					st.factory = val
				}
			case "jsxfrag":
				if st.fragment == "" {
					st.fragment = val
				}
			case "jsximportsource":
				if st.importSource == "" {
					st.importSource = val
				}
			case "jsxruntime":
				if st.runtime == "" {
					st.runtime = val
				}
			}
		}
		text = text[end+2:]
	}
	return st
}

// jsxRuntimeModule is the module the automatic JSX runtime imports from
// ("react/jsx-runtime"), or "" for the classic runtime (tsc's
// getJSXImplicitImportBase and getJSXRuntimeImport).
func (c *Checker) jsxRuntimeModule() string {
	st := c.jsxFile()
	if st.runtime == "classic" {
		return ""
	}
	o := c.jsxOptions
	if !(o.Mode == "react-jsx" || o.Mode == "react-jsxdev" || o.ImportSource != "" || st.importSource != "" || st.runtime == "automatic") {
		return ""
	}
	base := st.importSource
	if base == "" {
		base = o.ImportSource
	}
	if base == "" {
		base = "react"
	}
	if o.Mode == "react-jsxdev" {
		return base + "/jsx-dev-runtime"
	}
	return base + "/jsx-runtime"
}

// jsxFactoryNamespace is the root name of the JSX factory an element (or a
// fragment) is created with: the file's pragma, --jsxFactory (or
// --jsxFragmentFactory), --reactNamespace, or React (tsc's getJsxNamespace).
func (c *Checker) jsxFactoryNamespace(fragment bool) string {
	st := c.jsxFile()
	root := func(entity string) string {
		if i := strings.IndexByte(entity, '.'); i >= 0 {
			return entity[:i]
		}
		return entity
	}
	if fragment {
		if st.fragment != "" {
			return root(st.fragment)
		}
		if c.jsxOptions.FragmentFactory != "" {
			return root(c.jsxOptions.FragmentFactory)
		}
	} else if st.factory != "" {
		return root(st.factory)
	}
	if c.jsxOptions.Factory != "" {
		return root(c.jsxOptions.Factory)
	}
	if c.jsxOptions.ReactNamespace != "" {
		return c.jsxOptions.ReactNamespace
	}
	return "React"
}

// checkJSXPreconditions reports what an element needs in scope to compile:
// the automatic runtime's module (TS2875, once per file) or, under --jsx
// react, the factory's root name (TS2874), as tsc's markJsxAliasReferenced.
func (c *Checker) checkJSXPreconditions(node *parser.JSXElement) {
	if c.jsxOptions.Mode == "" || c.skipValidation() {
		return
	}
	st := c.jsxFile()
	if spec := c.jsxRuntimeModule(); spec != "" {
		if !st.runtimeChecked {
			st.runtimeChecked = true
			if c.moduleLoader != nil {
				_, err := c.moduleLoader.LoadModule(spec, c.currentFilePath())
				st.runtimeOK = err == nil
			}
			if !st.runtimeOK && c.moduleLoader != nil {
				if c.classicModuleResolution {
					c.reportModuleNotFound(node, spec)
				} else {
					c.addErrorWithCode(node, "TS2875", fmt.Sprintf("This JSX tag requires the module path '%s' to exist, but none could be found. Make sure you have types for the appropriate package installed.", spec))
				}
			}
		}
		if st.runtimeOK {
			return
		}
	}
	if c.jsxOptions.Mode != "react" {
		return
	}
	var at parser.Node = node
	if !node.IsFragment() {
		at = node.TagName
	}
	names := []string{c.jsxFactoryNamespace(node.IsFragment())}
	if node.IsFragment() {
		if names[0] == "null" {
			names = nil
		}
		if st.factory != "" {
			names = append(names, c.jsxFactoryNamespace(false))
		}
	}
	for _, name := range names {
		if _, _, ok := c.env.Resolve(name); !ok {
			c.addErrorWithCode(at, "TS2874", fmt.Sprintf("This JSX tag requires '%s' to be in scope, but it could not be found.", name))
		}
	}
}
