package checker

import (
	"fmt"
	"slices"

	"github.com/nooga/paserati/pkg/parser"
	"github.com/nooga/paserati/pkg/types"
	"github.com/nooga/paserati/pkg/vm"
)

// maxTemplateTexts bounds the union a template literal type distributes into
// (tsc gives up with TS2590 at 100000).
const maxTemplateTexts = 10000

// computeTemplateLiteralType is tsc's getTemplateLiteralType: texts known now
// join the text around them, a template in a template is spliced in, unions
// distribute (`x${"a" | 1}` is "xa" | "x1") and never makes the whole never.
// nil when the union would be too large.
func (c *Checker) computeTemplateLiteralType(tlt *types.TemplateLiteralType) types.Type {
	products := [][]types.TemplateLiteralPart{nil}
	extend := func(choices ...[]types.TemplateLiteralPart) bool {
		if len(products)*len(choices) > maxTemplateTexts {
			return false
		}
		next := make([][]types.TemplateLiteralPart, 0, len(products)*len(choices))
		for _, product := range products {
			for _, choice := range choices {
				next = append(next, joinTemplateParts(product, choice))
			}
		}
		products = next
		return true
	}
	for _, part := range tlt.Parts {
		var choices [][]types.TemplateLiteralPart
		if part.IsLiteral {
			choices = [][]types.TemplateLiteralPart{{part}}
		} else if choices = templateChoices(part.Type); len(choices) == 0 {
			return types.Never
		}
		if !extend(choices...) {
			return nil
		}
	}
	members := make([]types.Type, len(products))
	for i, parts := range products {
		members[i] = templateOfParts(parts)
	}
	return types.NewUnionType(members...)
}

// joinTemplateParts is parts followed by more, adjoining texts joined.
func joinTemplateParts(parts, more []types.TemplateLiteralPart) []types.TemplateLiteralPart {
	out := slices.Clone(parts)
	for _, p := range more {
		if p.IsLiteral {
			if p.Literal == "" {
				continue
			}
			if last := len(out) - 1; last >= 0 && out[last].IsLiteral {
				out[last].Literal += p.Literal
				continue
			}
		}
		out = append(out, p)
	}
	return out
}

// templateOfParts is the type normalized parts stand for: a string literal
// without interpolations, and string for `${string}`.
func templateOfParts(parts []types.TemplateLiteralPart) types.Type {
	switch {
	case len(parts) == 0:
		return &types.LiteralType{Value: vm.String("")}
	case len(parts) == 1 && parts[0].IsLiteral:
		return &types.LiteralType{Value: vm.String(parts[0].Literal)}
	case len(parts) == 1:
		if _, isMapping := parts[0].Type.(*types.StringMappingType); isMapping {
			return parts[0].Type
		}
	}
	if !slices.ContainsFunc(parts, func(p types.TemplateLiteralPart) bool { return p.Type != types.String }) {
		return types.String
	}
	return &types.TemplateLiteralType{Parts: parts}
}

// templateChoices lists what a type interpolated in a template literal type
// contributes to it, one alternative for each member of a union.
func templateChoices(t types.Type) [][]types.TemplateLiteralPart {
	if texts, ok := templateTexts(t); ok {
		choices := make([][]types.TemplateLiteralPart, len(texts))
		for i, text := range texts {
			choices[i] = []types.TemplateLiteralPart{{IsLiteral: true, Literal: text}}
		}
		return choices
	}
	switch tt := t.(type) {
	case *types.TemplateLiteralType:
		return [][]types.TemplateLiteralPart{tt.Parts}
	case *types.UnionType:
		var choices [][]types.TemplateLiteralPart
		for _, m := range tt.Types {
			choices = append(choices, templateChoices(m)...)
		}
		return choices
	}
	if t == types.Never {
		return nil
	}
	return [][]types.TemplateLiteralPart{{{Type: t}}}
}

// mapTemplateHoles is t with f applied to its interpolated types, computed
// when their texts are known by then.
func (c *Checker) mapTemplateHoles(t *types.TemplateLiteralType, f func(types.Type) types.Type) types.Type {
	out := &types.TemplateLiteralType{Parts: slices.Clone(t.Parts)}
	for i, part := range out.Parts {
		if !part.IsLiteral {
			out.Parts[i].Type = c.settleTemplateHole(f(part.Type))
		}
	}
	if computed := c.computeTemplateLiteralType(out); computed != nil {
		return computed
	}
	return out
}

// settleTemplateHole evaluates a reference to an alias in a template literal
// type, its own as a rule: `${Head}${Capitalize<Camel<Tail>>}`.
func (c *Checker) settleTemplateHole(t types.Type) types.Type {
	switch tt := t.(type) {
	case *types.StringMappingType:
		if inner := c.settleTemplateHole(tt.Type); inner != tt.Type {
			return types.NewStringMappingType(tt.Kind, inner)
		}
	case *types.GenericTypeAliasForwardReference:
		if !awaitsInference(tt) && !slices.ContainsFunc(tt.TypeArguments, mentionsParameter) {
			return c.settleType(tt)
		}
	}
	return t
}

// templateTexts lists the texts a unit type, or a union of them, has in a
// template literal type (tsc's getTemplateStringForType).
func templateTexts(t types.Type) ([]string, bool) {
	switch tt := t.(type) {
	case *types.LiteralType:
		return []string{tt.Value.ToString()}, true
	case *types.EnumMemberType:
		switch v := tt.Value.(type) {
		case string:
			return []string{v}, true
		case float64:
			return []string{jsNumberKey(v)}, true
		case int:
			return []string{fmt.Sprint(v)}, true
		}
		return nil, false // a computed member
	case *types.EnumType:
		return templateTexts(tt.UnionOfMembers())
	case *types.UnionType:
		var texts []string
		for _, m := range tt.Types {
			more, ok := templateTexts(m)
			if !ok {
				return nil, false
			}
			texts = append(texts, more...)
		}
		return texts, true
	}
	switch t {
	case types.Null:
		return []string{"null"}, true
	case types.Undefined:
		return []string{"undefined"}, true
	case types.Boolean:
		return []string{"false", "true"}, true
	}
	return nil, false
}

// constantTemplate is the text of a template expression whose substitutions
// are all constant (tsc's evaluate): literals, enum members, and `const`
// variables initialized with one.
func (c *Checker) constantTemplate(node *parser.TemplateLiteral) (string, bool) {
	resolve := func(qualifier, name string) (parser.EnumConst, bool) {
		if qualifier == "" {
			return c.evalConstVariable(name, node, 0)
		}
		if t, _, found := c.env.Resolve(qualifier); found {
			if enum, ok := t.(*types.EnumType); ok {
				if v := c.enumConsts[enum][name]; v != nil {
					return *v, true
				}
			}
		}
		return parser.EnumConst{}, false
	}
	v, ok := parser.EvalEnumConstShadow(node, resolve, c.isUserBinding)
	return v.Str, ok && v.IsString
}
