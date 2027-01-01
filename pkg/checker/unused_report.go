package checker

import (
	"fmt"
	"strings"
	"unicode/utf8"

	"github.com/nooga/paserati/pkg/errors"
	"github.com/nooga/paserati/pkg/lexer"
	"github.com/nooga/paserati/pkg/parser"
)

// nameDecl is one declaration of a name, with what decides how it is reported
// when nothing uses it.
type nameDecl struct {
	name    *parser.Identifier
	ambient bool
	// isType is a class, interface, type alias, enum or type-only import.
	isType    bool
	imported  *importClause
	list      *variableList // of a variable, in a pattern or not
	using     bool
	parameter *parser.Parameter
	restParam bool
	// pattern, part and last describe a variable a pattern binds.
	pattern *bindingPattern
	part    patternPart
	last    bool
}

type importClause struct {
	node   *parser.ImportDeclaration
	size   int
	unused []*nameDecl
}

// variableList is the declarations after one `let`, `const` or `var`.
type variableList struct {
	token  *lexer.Token
	size   int
	loop   bool // the head of a for-in or for-of
	unused []unusedVariable
}

// unusedVariable is a declaration none of whose names is used: a variable or a
// pattern of one element.
type unusedVariable struct {
	name    string
	node    parser.Node
	pattern *bindingPattern
}

type bindingPattern struct {
	node      parser.Node
	object    bool
	size      int
	rest      bool // ends in `...rest`
	parameter bool
	nested    bool
	list      *variableList
	unused    []*nameDecl
}

const (
	neverRead       = "'%s' is declared but its value is never read."
	declaredNotUsed = "'%s' is declared but never used."
)

func startsWithUnderscore(name string) bool { return strings.HasPrefix(name, "_") }

// unusedKind says which option asks for a report.
type unusedKind bool

const (
	unusedLocal     unusedKind = false
	unusedParameter unusedKind = true
)

func (w *unusedWalk) wants(kind unusedKind) bool {
	if kind == unusedParameter {
		return w.c.noUnusedParameters
	}
	return w.c.noUnusedLocals
}

func (w *unusedWalk) report(node parser.Node, kind unusedKind, code, message string) {
	if w.wants(kind) {
		w.c.addErrorWithCode(node, code, message)
	}
}

func (w *unusedWalk) reportToken(token *lexer.Token, kind unusedKind, code, message string) {
	if token == nil || !w.wants(kind) {
		return
	}
	w.c.addErrorAtPosition(errors.Position{
		Line: token.Line, Column: token.Column, StartPos: token.StartPos, EndPos: token.EndPos, Source: w.c.source,
	}, code, message)
}

// reportBefore reports at the nearest open before node: the bracket of its
// pattern or type parameter list, which the tree does not keep.
func (w *unusedWalk) reportBefore(node parser.Node, open byte, kind unusedKind, code, message string) {
	token := parser.GetTokenFromNode(node)
	if w.c.source != nil && token.StartPos <= len(w.c.source.Content) {
		if at := strings.LastIndexByte(w.c.source.Content[:token.StartPos], open); at >= 0 {
			w.reportAt(at, kind, code, message)
			return
		}
	}
	w.report(node, kind, code, message)
}

// reportAt reports at a byte offset of the file.
func (w *unusedWalk) reportAt(offset int, kind unusedKind, code, message string) {
	if !w.wants(kind) || w.c.source == nil || offset > len(w.c.source.Content) {
		return
	}
	before := w.c.source.Content[:offset]
	w.c.addErrorAtPosition(errors.Position{
		Line:     strings.Count(before, "\n") + 1,
		Column:   utf8.RuneCountInString(before[strings.LastIndexByte(before, '\n')+1:]) + 1,
		StartPos: offset, EndPos: offset + 1, Source: w.c.source,
	}, code, message)
}

// mayStayUnused is tsc's isValidUnusedLocalDeclaration.
func (d *nameDecl) mayStayUnused() bool {
	switch {
	case d.pattern != nil:
		return startsWithUnderscore(d.name.Value) && (!d.pattern.object || d.part.renamed)
	case d.list != nil:
		return d.list.loop && startsWithUnderscore(d.name.Value)
	}
	return d.imported != nil && startsWithUnderscore(d.name.Value)
}

// checkNames has the unused names of a scope reported (tsc's
// checkUnusedLocalsAndParameters).
func (w *unusedWalk) checkNames(names *nameTable) {
	if w.ambient {
		return
	}
	w.checks = append(w.checks, func() { w.reportNames(names) })
}

func (w *unusedWalk) reportNames(names *nameTable) {
	var imports []*importClause
	var patterns []*bindingPattern
	var lists []*variableList
	addVariable := func(list *variableList, v unusedVariable) {
		if len(list.unused) == 0 {
			lists = append(lists, list)
		}
		list.unused = append(list.unused, v)
	}
	addElement := func(d *nameDecl) {
		if len(d.pattern.unused) == 0 {
			patterns = append(patterns, d.pattern)
		}
		d.pattern.unused = append(d.pattern.unused, d)
	}
	for _, name := range names.order {
		if name.typeParameter && name.meanings&valueMeaning == 0 || name.typeParameter && name.uses&valueMeaning != 0 ||
			!name.typeParameter && name.uses != 0 || name.exported {
			continue
		}
		for _, d := range name.decls {
			if d.ambient || d.mayStayUnused() {
				continue
			}
			switch {
			case d.imported != nil:
				if len(d.imported.unused) == 0 {
					imports = append(imports, d.imported)
				}
				d.imported.unused = append(d.imported.unused, d)
			case d.pattern != nil && d.pattern.object:
				// `{ a, ...rest }` leaves a out of rest.
				if d.last || !d.pattern.rest {
					addElement(d)
				}
			case d.pattern != nil && d.pattern.parameter:
				addElement(d)
			case d.pattern != nil:
				w.report(d.name, unusedLocal, errors.TS6133, fmt.Sprintf(neverRead, name.name))
			case d.list != nil:
				if !d.using || !startsWithUnderscore(name.name) {
					addVariable(d.list, unusedVariable{name: name.name, node: d.name})
				}
			case d.parameter != nil || d.restParam:
				if !(d.parameter != nil && isParameterProperty(d.parameter)) && !startsWithUnderscore(name.name) {
					w.report(d.name, unusedParameter, errors.TS6133, fmt.Sprintf(neverRead, name.name))
				}
			default:
				w.reportLocal(d)
			}
		}
	}
	for _, clause := range imports {
		switch {
		case len(clause.unused) < clause.size:
			for _, d := range clause.unused {
				w.reportLocal(d)
			}
		case clause.size == 1:
			w.report(clause.node, unusedLocal, errors.TS6133, fmt.Sprintf(neverRead, clause.unused[0].name.Value))
		default:
			w.report(clause.node, unusedLocal, errors.TS6192, "All imports in import declaration are unused.")
		}
	}
	for _, p := range patterns {
		kind := unusedKind(p.parameter)
		first := p.unused[0].name.Value
		switch {
		case len(p.unused) < p.size:
			for _, d := range p.unused {
				w.report(d.name, kind, errors.TS6133, fmt.Sprintf(neverRead, d.name.Value))
			}
		case p.size == 1 && p.list != nil && !p.nested:
			addVariable(p.list, unusedVariable{name: first, pattern: p})
		case p.size == 1:
			w.reportPattern(p, kind, errors.TS6133, fmt.Sprintf(neverRead, first))
		default:
			w.reportPattern(p, kind, errors.TS6198, "All destructured elements are unused.")
		}
	}
	for _, list := range lists {
		if len(list.unused) == list.size && list.size > 1 {
			w.reportToken(list.token, unusedLocal, errors.TS6199, "All variables are unused.")
			continue
		}
		for _, v := range list.unused {
			message := fmt.Sprintf(neverRead, v.name)
			if v.pattern != nil {
				w.reportPattern(v.pattern, unusedLocal, errors.TS6133, message)
			} else {
				w.report(v.node, unusedLocal, errors.TS6133, message)
			}
		}
	}
}

func (w *unusedWalk) reportLocal(d *nameDecl) {
	if d.isType {
		w.report(d.name, unusedLocal, errors.TS6196, fmt.Sprintf(declaredNotUsed, d.name.Value))
		return
	}
	w.report(d.name, unusedLocal, errors.TS6133, fmt.Sprintf(neverRead, d.name.Value))
}

func (w *unusedWalk) reportPattern(p *bindingPattern, kind unusedKind, code, message string) {
	switch p.node.(type) {
	case *parser.ObjectDestructuringDeclaration:
		w.reportBefore(p.unused[0].part.start, '{', kind, code, message)
	case *parser.ArrayDestructuringDeclaration:
		w.reportBefore(p.unused[0].part.start, '[', kind, code, message)
	default:
		w.report(p.node, kind, code, message)
	}
}

// checkTypeParameters has the unused type parameters of node reported (tsc's
// checkUnusedTypeParameters). of is the name node declares, nil when it has
// none: its declarations share their type parameters, and the last is the one
// reported.
func (w *unusedWalk) checkTypeParameters(of *usedName, node parser.Node, params []*parser.TypeParameter, names *nameTable) {
	if len(params) == 0 || w.ambient {
		return
	}
	w.checks = append(w.checks, func() {
		if of != nil && (of.lastContainer() != node || of.shared) {
			return
		}
		for rest := params; len(rest) > 0; {
			// Each @template tag has a list of its own.
			n := 1
			for n < len(rest) && (rest[n].JSDoc == nil || rest[0].JSDoc != nil && rest[n].JSDoc.Tag == rest[0].JSDoc.Tag) {
				n++
			}
			w.reportTypeParameters(rest[:n], names)
			rest = rest[n:]
		}
	})
}

func (w *unusedWalk) reportTypeParameters(params []*parser.TypeParameter, names *nameTable) {
	var unused []*parser.TypeParameter
	for _, tp := range params {
		if tp.Name == nil || startsWithUnderscore(tp.Name.Value) {
			continue
		}
		if name := names.byName[tp.Name.Value]; name != nil && name.uses&typeMeaning == 0 {
			unused = append(unused, tp)
		}
	}
	if len(unused) == 0 {
		return
	}
	if len(unused) < len(params) {
		for _, tp := range unused {
			message := fmt.Sprintf(neverRead, tp.Name.Value)
			if tp.JSDoc != nil {
				w.reportAt(tp.JSDoc.Name, unusedParameter, errors.TS6133, message)
			} else {
				w.report(tp, unusedParameter, errors.TS6133, message)
			}
		}
		return
	}
	code, message := errors.TS6205, "All type parameters are unused."
	if len(params) == 1 {
		code, message = errors.TS6133, fmt.Sprintf(neverRead, unused[0].Name.Value)
	}
	if params[0].JSDoc != nil {
		w.reportAt(params[0].JSDoc.Tag, unusedParameter, code, message)
	} else {
		w.reportBefore(params[0], '<', unusedParameter, code, message)
	}
}
