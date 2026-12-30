package checker

import (
	"fmt"

	"github.com/nooga/paserati/pkg/parser"
	"github.com/nooga/paserati/pkg/types"
	"github.com/nooga/paserati/pkg/vm"
)

// maxTemplateTexts bounds the union a template literal type distributes into
// (tsc gives up with TS2590 at 100000).
const maxTemplateTexts = 10000

// computeTemplateLiteralType evaluates a template literal type all of whose
// parts are known texts to a string literal, or to the union of them when
// parts are unions: `x${"a" | 1}` is "xa" | "x1". It returns nil when some
// part is not known (string, a type parameter).
func (c *Checker) computeTemplateLiteralType(tlt *types.TemplateLiteralType) types.Type {
	texts := []string{""}
	for _, part := range tlt.Parts {
		choices := []string{part.Literal}
		if !part.IsLiteral {
			var ok bool
			if choices, ok = templateTexts(part.Type); !ok {
				return nil
			}
		}
		if len(texts)*len(choices) > maxTemplateTexts {
			return nil
		}
		next := make([]string, 0, len(texts)*len(choices))
		for _, text := range texts {
			for _, choice := range choices {
				next = append(next, text+choice)
			}
		}
		texts = next
	}
	members := make([]types.Type, len(texts))
	for i, text := range texts {
		members[i] = &types.LiteralType{Value: vm.String(text)}
	}
	return types.NewUnionType(members...)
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
