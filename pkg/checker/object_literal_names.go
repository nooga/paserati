package checker

import (
	"fmt"

	"github.com/nooga/paserati/pkg/errors"
	"github.com/nooga/paserati/pkg/parser"
)

// objectLiteralNames checks the member names of one object literal for
// duplicates as its properties are visited in order: the grammar rules of
// tsc's checkGrammarObjectLiteralExpression, and the binder's TS2300 for an
// accessor that cannot share a symbol with what is already declared.
type objectLiteralNames struct {
	kinds    map[string]memberKind
	declared map[string]*literalSymbol
	// stopped is set by an error after which tsc checks no more names.
	stopped    bool
	protoColon bool
}

// literalSymbol is the symbol the binder makes for a member name.
type literalSymbol struct {
	kind memberKind
	keys []parser.Expression
}

func literalMemberKind(prop *parser.ObjectProperty) memberKind {
	if md, ok := prop.Value.(*parser.MethodDefinition); ok {
		switch md.Kind {
		case "getter":
			return kindGetter
		case "setter":
			return kindSetter
		}
	}
	if isObjectLiteralMethod(prop.Value) {
		return kindMethod
	}
	return kindProperty
}

// add checks the property called name against the ones before it.
func (n *objectLiteralNames) add(c *Checker, prop *parser.ObjectProperty, name string, shorthand bool) {
	if name == "__COMPUTED_PROPERTY__" || name == "__UNKNOWN_KEY__" {
		return
	}
	kind := literalMemberKind(prop)
	if name == "__proto__" {
		// Annex B.3.1: only two `__proto__: value` members clash.
		if kind == kindProperty && !shorthand {
			if n.protoColon {
				c.addError(prop.Key, "duplicate __proto__ fields are not allowed")
			}
			n.protoColon = true
		}
		return
	}
	if n.kinds == nil {
		n.kinds = map[string]memberKind{}
		n.declared = map[string]*literalSymbol{}
	}
	n.bind(c, prop.Key, name, kind)
	if n.stopped {
		return
	}
	existing := n.kinds[name]
	report := func(code, message string) {
		if !c.grammarErrorsSuppressed() {
			c.addErrorWithCode(prop.Key, code, message)
		}
	}
	switch {
	case existing == 0:
		n.kinds[name] = kind
	case kind == kindMethod && existing == kindMethod:
		report(errors.TS2300, duplicateIdentifier(prop.Key, name))
	case kind == kindProperty && existing == kindProperty:
		report(errors.TS1117, "An object literal cannot have multiple properties with the same name.")
	case kind&kindAccessor != 0 && existing&kindAccessor != 0:
		if existing&kind == 0 {
			n.kinds[name] = existing | kind
			return
		}
		report(errors.TS1118, "An object literal cannot have multiple get/set accessors with the same name.")
		n.stopped = true
	default:
		report(errors.TS1119, "An object literal cannot have property and accessor with the same name.")
		n.stopped = true
	}
}

// bind declares name as the binder does. A property or a method joins any
// symbol; an accessor only its counterpart, and is otherwise reported along
// with every declaration of the symbol it meets.
func (n *objectLiteralNames) bind(c *Checker, key parser.Expression, name string, kind memberKind) {
	symbol := n.declared[name]
	if symbol == nil {
		symbol = &literalSymbol{}
		n.declared[name] = symbol
	}
	if kind&kindAccessor != 0 && symbol.kind&^(kindAccessor&^kind) != 0 {
		for _, k := range append(symbol.keys, key) {
			c.addErrorWithCode(k, errors.TS2300, duplicateIdentifier(k, name))
		}
		return
	}
	symbol.kind |= kind
	symbol.keys = append(symbol.keys, key)
}

func duplicateIdentifier(key parser.Expression, name string) string {
	if _, ok := key.(*parser.StringLiteral); ok {
		name = "'" + name + "'"
	}
	return fmt.Sprintf("Duplicate identifier '%s'.", name)
}
