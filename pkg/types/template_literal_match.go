package types

import (
	"slices"
	"strconv"
	"strings"
	"unicode/utf8"

	"github.com/nooga/paserati/pkg/vm"
)

// assignableToTemplateLiteral decides assignability to a template literal
// type: a string literal must match its pattern, a union must match member by
// member, an identical template matches. decided is false for source kinds it
// has no rule for, which fall through to the general checks.
func (r *Relation) assignableToTemplateLiteral(source Type, target *TemplateLiteralType) (result bool, decided bool) {
	switch s := source.(type) {
	case *LiteralType:
		if s.Value.Type() != vm.TypeString {
			return false, true
		}
		return r.matchesTemplate([]string{s.Value.ToString()}, nil, target), true
	case *UnionType:
		for _, member := range s.Types {
			if !r.IsAssignable(member, target) {
				return false, true
			}
		}
		return true, true
	case *TemplateLiteralType:
		texts, holes := TemplateSpans(s)
		return r.matchesTemplate(texts, holes, target), true
	}
	if source == String {
		return false, true
	}
	return false, false
}

// TemplateSpans splits a template literal type into its texts and the types
// between them; there is always one text more than there are
func TemplateSpans(t *TemplateLiteralType) (texts []string, holes []Type) {
	texts = []string{""}
	for _, p := range t.Parts {
		if p.IsLiteral {
			texts[len(texts)-1] += p.Literal
			continue
		}
		holes = append(holes, p.Type)
		texts = append(texts, "")
	}
	return texts, holes
}

// TemplateOf is the inverse of TemplateSpans, a string literal type where
// there are no
func TemplateOf(texts []string, holes []Type) Type {
	if len(holes) == 0 {
		return &LiteralType{Value: vm.String(texts[0])}
	}
	t := &TemplateLiteralType{}
	for i, text := range texts {
		if text != "" {
			t.Parts = append(t.Parts, TemplateLiteralPart{IsLiteral: true, Literal: text})
		}
		if i < len(holes) {
			t.Parts = append(t.Parts, TemplateLiteralPart{Type: holes[i]})
		}
	}
	return t
}

// MatchTemplateTexts is tsc's inferFromLiteralPartsToTemplateLiteral: each
// text of target after the first is searched for from where the previous one
// ended, and a hole takes what lies between two of them. Between two adjacent
// holes the first takes a single character.
func MatchTemplateTexts(texts []string, holes []Type, target *TemplateLiteralType) ([]Type, bool) {
	want, _ := TemplateSpans(target)
	last, lastWant := len(texts)-1, len(want)-1
	start, end := want[0], want[lastWant]
	if last == 0 && len(texts[0]) < len(start)+len(end) || !strings.HasPrefix(texts[0], start) || !strings.HasSuffix(texts[last], end) {
		return nil, false
	}
	texts = slices.Clone(texts)
	texts[last] = strings.TrimSuffix(texts[last], end)
	var out []Type
	seg, pos := 0, len(start)
	take := func(s, p int) {
		if s == seg {
			out = append(out, TemplateOf([]string{texts[s][pos:p]}, nil))
		} else {
			between := append([]string{texts[seg][pos:]}, texts[seg+1:s]...)
			out = append(out, TemplateOf(append(between, texts[s][:p]), holes[seg:s]))
		}
		seg, pos = s, p
	}
	for _, delim := range want[1:max(lastWant, 1)] {
		switch {
		case delim != "":
			s, p := seg, pos
			for {
				if i := strings.Index(texts[s][p:], delim); i >= 0 {
					p += i
					break
				}
				if s++; s == len(texts) {
					return nil, false
				}
				p = 0
			}
			take(s, p)
			pos += len(delim)
		case pos < len(texts[seg]):
			_, size := utf8.DecodeRuneInString(texts[seg][pos:])
			take(seg, pos+size)
		case seg < last:
			take(seg+1, 0)
		default:
			return nil, false
		}
	}
	take(last, len(texts[last]))
	return out, true
}

// matchesTemplateHole reports whether s is a string an interpolated type
// `${T}` can produce.
func (r *Relation) matchesTemplateHole(t Type, s string) bool {
	switch tt := t.(type) {
	case *LiteralType:
		return tt.Value.ToString() == s
	case *InferType:
		return tt.Extends == nil || r.matchesTemplateHole(tt.Extends, s)
	case *UnionType:
		for _, m := range tt.Types {
			if r.matchesTemplateHole(m, s) {
				return true
			}
		}
		return false
	case *TemplateLiteralType:
		return r.matchesTemplate([]string{s}, nil, tt)
	case *StringMappingType:
		// s is in Mapping<X> when the mapping leaves it unchanged and X
		// produces it.
		return ApplyStringMapping(tt.Kind, s) == s && r.matchesTemplateHole(tt.Type, s)
	}
	switch t {
	case String, Any:
		return true
	case Number:
		return isNumericTemplateText(s)
	case BigInt:
		if s == "" {
			return false
		}
		start := 0
		if s[0] == '-' {
			start = 1
		}
		if start == len(s) {
			return false
		}
		for i := start; i < len(s); i++ {
			if s[i] < '0' || s[i] > '9' {
				return false
			}
		}
		return true
	case Boolean:
		return s == "true" || s == "false"
	case Null:
		return s == "null"
	case Undefined:
		return s == "undefined"
	case Symbol, Void, Never, Unknown:
		return false
	}
	// A type the matcher doesn't model (a type parameter, an intrinsic like
	// Capitalize<...>): accept rather than report a false error.
	return true
}

// isNumericTemplateText reports whether s is numeric text `${number}`
// accepts: a finite number literal, optionally signed.
func isNumericTemplateText(s string) bool {
	if s == "" {
		return false
	}
	c := s[0]
	if !(c >= '0' && c <= '9') && c != '.' && c != '-' && c != '+' {
		return false
	}
	if len(s) > 2 && s[0] == '0' {
		switch s[1] {
		case 'x', 'X', 'o', 'O', 'b', 'B':
			_, err := strconv.ParseInt(s[2:], map[byte]int{'x': 16, 'X': 16, 'o': 8, 'O': 8, 'b': 2, 'B': 2}[s[1]], 64)
			return err == nil
		}
	}
	for i := 0; i < len(s); i++ {
		if s[i] == '_' {
			return false
		}
	}
	_, err := strconv.ParseFloat(s, 64)
	return err == nil
}

// matchesTemplate reports whether a template with the given texts and holes, a
// string literal when it has no holes, is one target describes (tsc's
// isTypeMatchedByTemplateLiteralType).
func (r *Relation) matchesTemplate(texts []string, holes []Type, target *TemplateLiteralType) bool {
	want, targetHoles := TemplateSpans(target)
	matches := holes
	if len(holes) == 0 || !slices.Equal(texts, want) {
		var ok bool
		if matches, ok = MatchTemplateTexts(texts, holes, target); !ok {
			return false
		}
	}
	for i, m := range matches {
		if !r.fitsTemplateHole(m, targetHoles[i]) {
			return false
		}
	}
	return true
}

// fitsTemplateHole reports whether source, a string literal or template
// literal type or a hole's own type, may stand in the hole target.
func (r *Relation) fitsTemplateHole(source, target Type) bool {
	if source == nil || target == nil {
		return false
	}
	if lit, ok := source.(*LiteralType); ok && lit.Value.Type() == vm.TypeString {
		return r.matchesTemplateHole(target, lit.Value.ToString())
	}
	if target == String || target == Any || r.IsAssignable(source, target) {
		return true
	}
	if t, ok := source.(*TemplateLiteralType); ok {
		texts, holes := TemplateSpans(t)
		return len(holes) == 1 && texts[0] == "" && texts[1] == "" && r.IsAssignable(holes[0], target)
	}
	return false
}

func nonEmptyTemplateParts(parts []TemplateLiteralPart) []TemplateLiteralPart {
	out := make([]TemplateLiteralPart, 0, len(parts))
	for _, p := range parts {
		if p.IsLiteral && p.Literal == "" {
			continue
		}
		out = append(out, p)
	}
	return out
}
