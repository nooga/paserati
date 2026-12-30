package checker

import (
	"math"
	"slices"

	"github.com/nooga/paserati/pkg/types"
	"github.com/nooga/paserati/pkg/vm"
)

// Inference from string literal and template literal types to the holes of a
// template literal type (tsc's inferTypesFromTemplateLiteralType).

func templateHoles(t *types.TemplateLiteralType) []types.Type {
	_, holes := types.TemplateSpans(t)
	return holes
}

// inferTemplateHoles returns the type each hole of target takes for source,
// and false when source does not match target's texts.
func (c *Checker) inferTemplateHoles(source types.Type, target *types.TemplateLiteralType) ([]types.Type, bool) {
	switch s := source.(type) {
	case *types.LiteralType:
		if s.Value.Type() != vm.TypeString {
			return nil, false
		}
		return types.MatchTemplateTexts([]string{s.Value.ToString()}, nil, target)
	case *types.TemplateLiteralType:
		texts, holes := types.TemplateSpans(s)
		targetTexts, targetHoles := types.TemplateSpans(target)
		if !slices.Equal(texts, targetTexts) {
			return types.MatchTemplateTexts(texts, holes, target)
		}
		out := make([]types.Type, len(holes))
		for i, h := range holes {
			out[i] = h
			if want := c.apparentTemplateHole(targetHoles[i]); h != types.Any && !c.isAssignableWithExpansion(h, types.String) &&
				!c.isAssignableWithExpansion(c.apparentTemplateHole(h), want) {
				out[i] = types.TemplateOf([]string{"", ""}, []types.Type{h})
			}
		}
		return out, true
	}
	return nil, false
}

// apparentTemplateHole is a type parameter's constraint, or t.
func (c *Checker) apparentTemplateHole(t types.Type) types.Type {
	if tp, ok := t.(*types.TypeParameterType); ok && tp.Parameter != nil && tp.Parameter.Constraint != nil {
		return c.constraintOf(tp.Parameter)
	}
	return t
}

// templateHoleCandidate is what a hole constrained to constraint infers from
// the string literal type source: `infer N extends number` takes 200 from
// "200". A text that is no such value infers source itself.
func (c *Checker) templateHoleCandidate(source, constraint types.Type) types.Type {
	lit, ok := source.(*types.LiteralType)
	if !ok || constraint == nil || constraint == types.Any || lit.Value.Type() != vm.TypeString {
		return source
	}
	text := lit.Value.ToString()
	members := []types.Type{constraint}
	if u, ok := constraint.(*types.UnionType); ok {
		members = u.Types
	}
	if slices.Contains(members, types.Type(types.String)) {
		return source
	}
	number, isNumber := roundTripNumber(text)
	// In order of preference, as tsc's reduce over the constraint has it.
	for _, pick := range []func(t types.Type) types.Type{
		func(t types.Type) types.Type {
			switch tt := t.(type) {
			case *types.TemplateLiteralType, *types.StringMappingType:
				if c.rel.IsAssignable(source, tt) {
					return source
				}
			}
			return nil
		},
		func(t types.Type) types.Type {
			if tt, ok := t.(*types.LiteralType); ok && tt.Value.Type() == vm.TypeString && tt.Value.ToString() == text {
				return tt
			}
			return nil
		},
		func(t types.Type) types.Type {
			if _, isEnum := t.(*types.EnumType); isNumber && (t == types.Number || isEnum) {
				return &types.LiteralType{Value: vm.Number(number)}
			}
			return nil
		},
		func(t types.Type) types.Type {
			switch tt := t.(type) {
			case *types.EnumMemberType:
				if texts, ok := templateTexts(tt); ok && isNumber && texts[0] == text {
					return tt
				}
			case *types.LiteralType:
				if tt.Value.Type() != vm.TypeString && tt.Value.ToString() == text {
					return tt
				}
			}
			return nil
		},
		func(t types.Type) types.Type {
			switch {
			case t == types.BigInt:
				if n, ok := vm.StringToBigInt(text); ok && n.String() == text {
					return &types.LiteralType{Value: vm.NewBigInt(n)}
				}
			case t == types.Boolean:
				if text == "true" || text == "false" {
					return &types.LiteralType{Value: vm.BooleanValue(text == "true")}
				}
				return types.Boolean
			case t == types.Undefined && text == "undefined", t == types.Null && text == "null":
				return t
			}
			return nil
		},
	} {
		for _, m := range members {
			if t := pick(m); t != nil {
				return t
			}
		}
	}
	return source
}

// roundTripNumber is the finite number whose text is s.
func roundTripNumber(s string) (float64, bool) {
	if s == "" {
		return 0, false
	}
	n := vm.String(s).ToFloat()
	return n, !math.IsNaN(n) && !math.IsInf(n, 0) && jsNumberKey(n) == s
}

// tryInferTemplate matches checkType against a template literal pattern
// holding `infer` placeholders.
func (c *Checker) tryInferTemplate(checkType types.Type, pattern *types.TemplateLiteralType, inferences map[string]types.Type) bool {
	if u, ok := checkType.(*types.UnionType); ok {
		for _, m := range u.Types {
			if !c.tryInferTemplate(m, pattern, inferences) {
				return false
			}
		}
		return true
	}
	matches, ok := c.inferTemplateHoles(checkType, pattern)
	if !ok {
		return false
	}
	for i, hole := range templateHoles(pattern) {
		var names []string
		if collectInferTypeNames(hole, &names, map[types.Type]bool{}); len(names) == 0 {
			// The text a hole takes is one its type can produce.
			if !c.rel.IsAssignable(matches[i], &types.TemplateLiteralType{Parts: []types.TemplateLiteralPart{{Type: hole}}}) {
				return false
			}
			continue
		}
		candidate := matches[i]
		if it, ok := hole.(*types.InferType); ok {
			candidate = c.templateHoleCandidate(candidate, it.Constraint)
		}
		if !c.tryInferTypes(candidate, hole, inferences) {
			return false
		}
	}
	return true
}
