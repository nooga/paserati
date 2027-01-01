package checker

import (
	"fmt"
	"strconv"
	"strings"

	"github.com/nooga/paserati/pkg/parser"
	"github.com/nooga/paserati/pkg/types"
)

// discriminantAlias records what a binding was destructured from. Testing it
// (`kind === "circle"`) narrows by that discriminant, as tsc does:
//
//   - the source, of `const { kind } = shape` and `const kind = shape.kind`;
//   - the other bindings of the same pattern, of
//     `const { kind, payload } = action` and `({ kind, payload }: Action) =>`.
type discriminantAlias struct {
	base    string     // the reference it was read from, if any
	prop    string     // the property it names
	pattern string     // the name that stands for the pattern's value, if it narrows
	union   types.Type // the type of that value
}

// patternBinding is an element of a destructuring pattern.
type patternBinding struct {
	target     parser.Expression
	prop       string // the property or index, "" for a computed key or a rest element
	hasDefault bool
}

func objectPatternBindings(node *parser.ObjectDestructuringDeclaration) []patternBinding {
	var bindings []patternBinding
	for _, prop := range node.Properties {
		if prop == nil {
			continue
		}
		name, _ := literalPatternKey(prop.Key)
		bindings = append(bindings, patternBinding{prop.Target, name, prop.Default != nil})
	}
	if node.RestProperty != nil {
		bindings = append(bindings, patternBinding{target: node.RestProperty.Target})
	}
	return bindings
}

func arrayPatternBindings(node *parser.ArrayDestructuringDeclaration) []patternBinding {
	var bindings []patternBinding
	for i, element := range node.Elements {
		if element == nil || element.Target == nil {
			continue
		}
		b := patternBinding{target: element.Target, hasDefault: element.Default != nil}
		if !element.IsRest {
			b.prop = strconv.Itoa(i)
		}
		bindings = append(bindings, b)
	}
	return bindings
}

// destructuredParameterPrefix starts the names the parser gives parameters
// that are patterns; the function's body destructures them.
const destructuredParameterPrefix = "__destructured_param_"

// isParameterPattern reports whether value is the source of a parameter that
// is a pattern. Its type is the parameter's inside the function: without the
// undefined its default stands in for.
func isParameterPattern(value parser.Expression) bool {
	ident, ok := value.(*parser.Identifier)
	return ok && strings.HasPrefix(ident.Value, destructuredParameterPrefix)
}

// recordPattern notes the bindings of a pattern that destructures source, of
// type t. Only constants narrow, and parameters nothing assigns to; a binding
// with a default does not have the property's type.
func (c *Checker) recordPattern(bindings []patternBinding, isConst bool, source parser.Expression, t types.Type) {
	if !isConst {
		ident, _ := source.(*parser.Identifier)
		if ident == nil || ident.Value != restPatternSource && !strings.HasPrefix(ident.Value, destructuredParameterPrefix) || c.assignsBinding(bindings) {
			return
		}
	}
	base := ""
	if isConst {
		base = c.discriminatedRef(source)
	}
	pattern := ""
	if union, ok := t.(*types.UnionType); ok && len(bindings) >= 2 {
		c.patternCount++
		pattern = fmt.Sprintf("#pattern%d", c.patternCount)
		c.env.Define(pattern, union, true)
	}
	if base == "" && pattern == "" {
		return
	}
	for _, b := range bindings {
		target, ok := b.target.(*parser.Identifier)
		if !ok || b.prop == "" || b.hasDefault {
			continue
		}
		if !c.env.HasLocalSymbol(target.Value) {
			continue
		}
		if c.env.discriminantAliases == nil {
			c.env.discriminantAliases = map[string]discriminantAlias{}
		}
		c.env.discriminantAliases[target.Value] = discriminantAlias{base: base, prop: b.prop, pattern: pattern, union: t}
	}
}

// discriminatedRef is the key of source, if that is a reference guards can
// narrow; "" otherwise.
func (c *Checker) discriminatedRef(source parser.Expression) string {
	if ident, ok := source.(*parser.Identifier); ok {
		if _, _, found := c.env.Resolve(ident.Value); !found {
			return ""
		}
		return ident.Value
	}
	return expressionToNarrowingKey(source)
}

// noteDiscriminantConst notes a `const kind = shape.kind`.
func (c *Checker) noteDiscriminantConst(name string, init parser.Expression) {
	object, prop, chained, ok := discriminantAccess(init)
	if !ok || chained {
		return
	}
	if base := c.discriminatedRef(object); base != "" {
		if c.env.discriminantAliases == nil {
			c.env.discriminantAliases = map[string]discriminantAlias{}
		}
		c.env.discriminantAliases[name] = discriminantAlias{base: base, prop: prop}
	}
}

// assignsBinding reports whether the function being checked assigns to one of
// the bindings of its pattern parameter.
func (c *Checker) assignsBinding(bindings []patternBinding) bool {
	if isNilNode(c.currentBody) {
		return true
	}
	written := map[string]bool{}
	collectAnyWrites(written, c.currentBody)
	for _, b := range bindings {
		if target, ok := b.target.(*parser.Identifier); ok && written[target.Value] {
			return true
		}
	}
	return false
}

// destructured is what name was destructured from.
func (c *Checker) destructured(name string) (discriminantAlias, bool) {
	for e := c.env; e != nil; e = e.outer {
		if _, declared := e.symbols[name]; !declared {
			continue
		}
		if alias, ok := e.discriminantAliases[name]; ok {
			return alias, true
		}
		if e.declares || e.isFunctionScope {
			break // another variable; anything else narrows the same one
		}
	}
	return discriminantAlias{}, false
}

// destructuredDiscriminantGuard is the guard `alias === value` implies for the
// object alias was destructured from, when that is a union, and for the other
// bindings of its pattern. nil if there is none.
func (c *Checker) destructuredDiscriminantGuard(ident *parser.Identifier, value types.Type, negated bool) *TypeGuard {
	alias, ok := c.destructured(ident.Value)
	if !ok {
		return nil
	}
	guard := c.patternGuard(alias, value, negated)
	if alias.base == "" {
		return guard
	}
	if _, isUnion := c.memberRefType(alias.base).(*types.UnionType); !isUnion {
		return guard
	}
	return &TypeGuard{
		VariableName:      alias.base,
		IsNegated:         negated,
		DiscriminantProp:  alias.prop,
		DiscriminantValue: value,
		Also:              guard,
	}
}

// patternGuard narrows the value alias's pattern destructures by the property
// alias names; nil when that is not a discriminant.
func (c *Checker) patternGuard(alias discriminantAlias, value types.Type, negated bool) *TypeGuard {
	if alias.pattern == "" {
		return nil
	}
	guard := &TypeGuard{
		VariableName:      alias.pattern,
		IsNegated:         negated,
		DiscriminantProp:  alias.prop,
		DiscriminantValue: value,
	}
	if !c.isDiscriminantOf(alias.union, guard) {
		return nil
	}
	return guard
}

// impliedTruthEnv narrows what name being truthy, or falsy, says something
// about besides name: what the condition it was initialised with tests, the
// object it was destructured from and the other bindings of its pattern. nil
// if there is nothing.
func (c *Checker) impliedTruthEnv(truthy bool, name string) *Environment {
	saved := c.env
	defer func() { c.env = saved }()
	env := c.aliasedConditionEnv(truthy, name)
	if env != nil {
		c.env = env
	}
	alias, ok := c.destructured(name)
	if !ok {
		return env
	}
	narrow := func(guard *TypeGuard) {
		if narrowed := c.truthEnv(truthy, guard); narrowed != nil {
			env, c.env = narrowed, narrowed
		}
	}
	if alias.base != "" {
		if guard := (&TypeGuard{VariableName: alias.base, DiscriminantProp: alias.prop, DiscriminantValue: falsyDiscriminant}); c.isDiscriminant(guard) {
			narrow(guard)
		}
	}
	if guard := c.patternGuard(alias, falsyDiscriminant, false); guard != nil {
		narrow(guard)
	}
	return env
}

// dependentType is the type of name, t so far, given what is known of the
// other bindings of its pattern.
func (c *Checker) dependentType(name string, t types.Type) types.Type {
	alias, ok := c.destructured(name)
	if !ok || alias.pattern == "" {
		return t
	}
	value, _, found := c.env.Resolve(alias.pattern)
	if !found || value == alias.union {
		return t
	}
	if value == types.Never {
		return types.Never
	}
	var parts []types.Type
	for _, member := range unionMembers(value) {
		property, optional, has := c.discriminantProperty(member, alias.prop)
		switch {
		case !has || property == nil:
			return t
		case optional:
			property = types.NewUnionType(property, types.Undefined)
		}
		parts = append(parts, property)
	}
	dependent := types.NewUnionType(parts...)
	// It may be narrowed itself: what both leave.
	var left []types.Type
	for _, part := range unionMembers(dependent) {
		if c.rel.IsAssignable(part, t) {
			left = append(left, part)
			continue
		}
		for _, own := range unionMembers(t) {
			if c.rel.IsAssignable(own, part) {
				left = append(left, own)
			}
		}
	}
	if len(left) == 0 {
		return dependent
	}
	return types.NewUnionType(left...)
}

// narrowedPatternMember is the type guards leave the property key names of the
// value a pattern destructures: user, in `if (p.user) { const { user } = p }`.
// nil if none did.
func (c *Checker) narrowedPatternMember(value, key parser.Expression) types.Type {
	if ident, ok := key.(*parser.Identifier); ok && value != nil {
		return c.narrowedMember(&parser.MemberExpression{Token: ident.Token, Object: value, Property: ident})
	}
	return nil
}
