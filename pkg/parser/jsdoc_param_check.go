package parser

import (
	"fmt"
	"reflect"
	"strings"

	"github.com/nooga/paserati/pkg/lexer"
)

// JSDocDiagnostic is a checker error about a JSDoc tag of a JS file, at the
// position of Token.
type JSDocDiagnostic struct {
	Token *lexer.Token
	Code  string
	Msg   string
	// ImplicitAny marks a diagnostic reported only under noImplicitAny.
	ImplicitAny bool
}

func (p *Parser) addJSDocDiag(off int, length int, code, msg string) {
	if p.jsdocDiagAt == nil {
		p.jsdocDiagAt = map[int]bool{}
	}
	if p.jsdocDiagAt[off] {
		return
	}
	p.jsdocDiagAt[off] = true
	line, col := lineColAt(p.l.Input(), off)
	tok := &lexer.Token{Type: lexer.IDENT, Line: line, Column: col, StartPos: off, EndPos: off + length}
	p.jsdocDiags = append(p.jsdocDiags, JSDocDiagnostic{Token: tok, Code: code, Msg: msg})
}

// lineColAt returns the 1-based line and column of byte offset off.
func lineColAt(src string, off int) (int, int) {
	if off > len(src) {
		off = len(src)
	}
	line := 1 + strings.Count(src[:off], "\n")
	col := off - strings.LastIndexByte(src[:off], '\n')
	return line, col
}

// checkJSDocParamTags is tsc's checkJSDocParameterTag for the @param tags of
// the doc comment of a function: a tag naming no parameter is TS8024 (TS8029
// when the function reads `arguments`), and a qualified name without a
// documented object parent is TS8032.
func (p *Parser) checkJSDocParamTags(rng [2]int, fn Node) {
	var params []*Parameter
	var rest *RestParameter
	var body Node
	switch f := fn.(type) {
	case *FunctionLiteral:
		if f == nil {
			return
		}
		params, rest, body = f.Parameters, f.RestParameter, f.Body
	case *ArrowFunctionLiteral:
		if f == nil {
			return
		}
		params, rest, body = f.Parameters, f.RestParameter, f.Body
	default:
		return
	}
	var names []string
	var patterns []bool
	for _, prm := range params {
		if prm == nil || prm.IsThis {
			continue
		}
		name := ""
		if prm.Name != nil {
			name = prm.Name.Value
		}
		names = append(names, name)
		patterns = append(patterns, prm.Pattern != nil || prm.IsDestructuring || strings.HasPrefix(name, "__destructured_param"))
	}
	if rest != nil {
		name := ""
		if rest.Name != nil {
			name = rest.Name.Value
		}
		names = append(names, name)
		patterns = append(patterns, rest.Pattern != nil)
	}
	tags := p.docTags(rng)
	var paramTags []jsdocRawTag
	for _, t := range tags {
		switch t.name {
		case "param", "arg", "argument":
			paramTags = append(paramTags, t)
		}
	}
	usesArguments := -1
	objectTags := map[string]bool{}
	i := -1 // index among the top-level tags (tsc nests object properties)
	for k, t := range paramTags {
		name, nameOff := jsdocTagParamName(t)
		if name == "" {
			continue // FIXME: a missing name is TS1003 + TS8024 '' in tsc
		}
		if dot := strings.LastIndexByte(name, '.'); dot > 0 {
			parent := name[:dot]
			if objectTags[parent] {
				if jsdocObjectType(t.typ) {
					objectTags[name] = true
				}
				continue // a property of a documented object parameter
			}
		}
		if jsdocObjectType(t.typ) {
			objectTags[name] = true
		}
		i++
		found := false
		for _, n := range names {
			if n == name {
				found = true
				break
			}
		}
		if found {
			continue
		}
		if i < len(patterns) && patterns[i] {
			continue
		}
		if jsdocHasNestedTags(paramTags[k+1:], name) && anyTrue(patterns) {
			continue // an object type literal describes a destructured parameter
		}
		if usesArguments < 0 {
			usesArguments = 0
			if containsArgumentsRef(body) {
				usesArguments = 1
			}
		}
		if usesArguments == 0 {
			if dot := strings.LastIndexByte(name, '.'); dot > 0 {
				p.addJSDocDiag(nameOff, len(name), "TS8032", fmt.Sprintf("Qualified name '%s' is not allowed without a leading '@param {object} %s'.", name, name[:dot]))
			} else {
				p.addJSDocDiag(nameOff, len(name), "TS8024", fmt.Sprintf("JSDoc '@param' tag has name '%s', but there is no parameter with that name.", name))
			}
		} else if k == len(paramTags)-1 && t.typOff >= 0 && !jsdocArrayType(t.typ) {
			p.addJSDocDiag(nameOff, len(name), "TS8029", fmt.Sprintf("JSDoc '@param' tag has name '%s', but there is no parameter with that name. It would match 'arguments' if it had an array type.", name))
		}
	}
}

// jsdocTagParamName reads the (possibly qualified) name of a @param tag and
// its source offset; "" when the tag has no readable name.
func jsdocTagParamName(t jsdocRawTag) (string, int) {
	rest, off := t.rest, t.restOff
	if strings.HasPrefix(rest, "[") {
		rest, off = strings.TrimLeft(rest[1:], " "), off+1+len(rest[1:])-len(strings.TrimLeft(rest[1:], " "))
	}
	if strings.HasPrefix(rest, "`") {
		end := strings.IndexByte(rest[1:], '`')
		if end <= 0 {
			return "", 0
		}
		return rest[1 : end+1], off + 1
	}
	end := 0
	for end < len(rest) && (isIdentByte(rest[end]) || rest[end] == '.' && end+1 < len(rest) && isIdentByte(rest[end+1])) {
		end++
	}
	name := rest[:end]
	if name == "" || name[0] >= '0' && name[0] <= '9' {
		return "", 0
	}
	if end < len(rest) && rest[end] == '[' {
		return "", 0 // `a[].b`: an array-of-objects property
	}
	return name, off
}

func jsdocObjectType(typ string) bool {
	switch strings.TrimSpace(typ) {
	case "object", "Object", "object[]", "Object[]", "Array.<Object>", "Array<Object>", "Array.<object>", "Array<object>":
		return true
	}
	return false
}

func jsdocArrayType(typ string) bool {
	typ = strings.TrimSpace(typ)
	return strings.HasSuffix(typ, "[]") || strings.HasPrefix(typ, "Array") || strings.HasPrefix(typ, "...") || strings.HasPrefix(typ, "ReadonlyArray")
}

// containsArgumentsRef reports whether a function body reads `arguments`
// outside any nested non-arrow function.
func containsArgumentsRef(body Node) bool {
	found := false
	seen := map[uintptr]bool{}
	var walk func(v reflect.Value)
	walk = func(v reflect.Value) {
		if found {
			return
		}
		switch v.Kind() {
		case reflect.Interface:
			if !v.IsNil() {
				walk(v.Elem())
			}
			return
		case reflect.Ptr:
			if v.IsNil() || v.Type() == tokenPtrType {
				return
			}
			if v.Type().Elem().PkgPath() != parserPkgPath {
				return
			}
			if seen[v.Pointer()] {
				return
			}
			seen[v.Pointer()] = true
			switch n := v.Interface().(type) {
			case *Identifier:
				if n.Value == "arguments" {
					found = true
				}
				return
			case *FunctionLiteral, *ClassDeclaration, *ClassExpression:
				return
			}
			walk(v.Elem())
		case reflect.Struct:
			for i := 0; i < v.NumField(); i++ {
				if v.Type().Field(i).IsExported() {
					walk(v.Field(i))
				}
			}
		case reflect.Slice:
			for j := 0; j < v.Len(); j++ {
				walk(v.Index(j))
			}
		}
	}
	if !isNilInterface(body) {
		walk(reflect.ValueOf(body))
	}
	return found
}

func anyTrue(bs []bool) bool {
	for _, b := range bs {
		if b {
			return true
		}
	}
	return false
}

// jsdocHasNestedTags reports whether the tags after a @param tag document
// properties of it (`@param {string} name.a`).
func jsdocHasNestedTags(after []jsdocRawTag, name string) bool {
	for _, t := range after {
		n, _ := jsdocTagParamName(t)
		if strings.HasPrefix(n, name+".") {
			return true
		}
	}
	return false
}

// checkJSDocFunctionTypes reports TS7014 for each Closure `function(...)` type
// without a return type in the file's doc comments (tsc's
// checkJSDocFunctionType; a `new:` signature is exempt).
func (p *Parser) checkJSDocFunctionTypes() {
	src := p.l.Input()
	for _, r := range p.l.DocRanges() {
		if !strings.Contains(src[r[0]:r[1]], "function") {
			continue
		}
		for _, t := range scanDocTags(src, r[0], r[1]) {
			if t.typOff < 0 {
				continue
			}
			typ := src[t.typOff : t.typOff+len(t.typ)]
			if typ != t.typ {
				continue // the type spans lines; its offsets are not plain
			}
			for i := 0; i < len(typ); i++ {
				if !jsdocFunctionAt(typ, i) {
					continue
				}
				open := strings.IndexByte(typ[i:], '(') + i
				end := matchParen(typ, open)
				if end < 0 {
					break
				}
				if strings.HasPrefix(strings.TrimSpace(typ[open+1:end]), "new:") {
					continue
				}
				if strings.HasPrefix(strings.TrimLeft(typ[end+1:], " "), ":") {
					continue
				}
				off := t.typOff + i
				if p.jsdocDiagAt[off] {
					continue
				}
				if p.jsdocDiagAt == nil {
					p.jsdocDiagAt = map[int]bool{}
				}
				p.jsdocDiagAt[off] = true
				line, col := lineColAt(src, off)
				tok := &lexer.Token{Type: lexer.IDENT, Line: line, Column: col, StartPos: off, EndPos: t.typOff + end + 1}
				p.jsdocDiags = append(p.jsdocDiags, JSDocDiagnostic{Token: tok, Code: "TS7014", Msg: "Function type, which lacks return-type annotation, implicitly has an 'any' return type.", ImplicitAny: true})
			}
		}
	}
}

// checkJSDocAugments is tsc's checkJSDocAugmentsTag: an @augments/@extends
// tag must document a class (TS8022), and name the class its extends clause
// names (TS8023).
func (p *Parser) checkJSDocAugments(stmt Statement, rng [2]int) {
	raw := p.l.Input()[rng[0]:rng[1]]
	if !strings.Contains(raw, "@augments") && !strings.Contains(raw, "@extends") {
		return
	}
	for _, t := range p.docTags(rng) {
		if t.name != "augments" && t.name != "extends" {
			continue
		}
		var super Expression
		isClass := false
		var hostTok *lexer.Token
		switch n := stmt.(type) {
		case *ClassDeclaration:
			isClass, super = n != nil, n.SuperClass
		case *ExportNamedDeclaration:
			if c, ok := n.Declaration.(*ClassDeclaration); ok && c != nil {
				isClass, super = true, c.SuperClass
			}
		case *ExpressionStatement:
			if fl, ok := n.Expression.(*FunctionLiteral); ok && fl != nil && fl.Name != nil {
				hostTok = fl.Name.Token
			}
			if c, ok := n.Expression.(*ClassExpression); ok && c != nil {
				isClass, super = true, c.SuperClass
			}
		}
		if !isClass {
			if hostTok != nil {
				p.addJSDocDiag(hostTok.StartPos, len(hostTok.Literal), "TS8022", fmt.Sprintf("JSDoc '@%s' is not attached to a class.", t.name))
			}
			return
		}
		ext, ok := super.(*Identifier)
		if !ok || ext == nil {
			return
		}
		name, off := "", 0
		if t.typOff >= 0 {
			name = strings.TrimSpace(t.typ)
			off = t.typOff + len(p.l.Input()[t.typOff:t.typOff+len(t.typ)]) - len(strings.TrimLeft(p.l.Input()[t.typOff:t.typOff+len(t.typ)], " "))
		} else {
			name, off = jsdocWord.FindString(t.rest), t.restOff
		}
		if g := strings.IndexByte(name, '<'); g >= 0 {
			name = name[:g]
		}
		if name == "" || !jsdocWord.MatchString(name) || len(jsdocWord.FindString(name)) != len(name) {
			return
		}
		if name != ext.Value {
			p.addJSDocDiag(off, len(name), "TS8023", fmt.Sprintf("JSDoc '@%s %s' does not match the 'extends %s' clause.", t.name, name, ext.Value))
		}
		return
	}
}
