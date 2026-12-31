package checker

import (
	"maps"

	"github.com/nooga/paserati/pkg/parser"
	"github.com/nooga/paserati/pkg/types"
)

// Aliased conditions (TypeScript 4.4): after `const ok = id !== undefined`,
// `if (ok)` narrows `id` the way the condition itself would, as long as what
// the condition tests cannot have changed in between: const variables and
// parameters that are never assigned.

// collectConstAliases maps each unannotated `const name = init` under
// body to its initializer; declared are all the variables there. A name declared by more than one const is
// ambiguous without scope resolution and is left out.
func collectConstAliases(body parser.Node) (found map[string]parser.Expression, declared map[string]bool) {
	found, declared = map[string]parser.Expression{}, map[string]bool{}
	ambiguous := map[string]bool{}
	forEachDescendant(body, func(n parser.Node) {
		switch n.(type) {
		case *parser.ConstStatement, *parser.LetStatement, *parser.VarStatement:
			for _, name := range parser.DeclaredNames(n.(parser.Statement)) {
				declared[name] = true
			}
		}
		stmt, ok := n.(*parser.ConstStatement)
		if !ok {
			return
		}
		for _, d := range stmt.Declarations {
			if d == nil || d.Name == nil || d.Value == nil || d.TypeAnnotation != nil {
				continue
			}
			if _, dup := found[d.Name.Value]; dup {
				ambiguous[d.Name.Value] = true
			}
			found[d.Name.Value] = d.Value
		}
	})
	for name := range ambiguous {
		delete(found, name)
	}
	return found, declared
}

// stableParameters are the parameters a function body never assigns.
func stableParameters(params []*parser.Parameter, body parser.Node) map[string]bool {
	stable := map[string]bool{}
	written := map[string]bool{}
	for _, key := range writtenRefs(body) {
		written[key] = true
	}
	for _, p := range params {
		if p != nil && p.Name != nil && !written[p.Name.Value] {
			stable[p.Name.Value] = true
		}
	}
	return stable
}

// enterConditionScope makes the parameters and consts of the function about
// to be checked the ones aliased conditions use, until the returned func
// runs. A const the program declares more than once is told apart when the
// function has one of them.
func (c *Checker) enterConditionScope(params []*parser.Parameter, body parser.Node) (leave func()) {
	outerParams, outerAliases := c.stableParams, c.constAliases
	c.stableParams = stableParameters(params, body)
	own, declared := collectConstAliases(body)
	if len(declared) > 0 {
		aliases := maps.Clone(outerAliases)
		if aliases == nil {
			aliases = map[string]parser.Expression{}
		}
		for name := range declared {
			delete(aliases, name)
		}
		maps.Copy(aliases, own)
		c.constAliases = aliases
	}
	return func() { c.stableParams, c.constAliases = outerParams, outerAliases }
}

// conditionReferencesStable reports whether every variable the condition
// reads is one an alias may rely on.
func (c *Checker) conditionReferencesStable(expr parser.Expression) bool {
	stable := true
	forEachDescendant(expr, func(n parser.Node) {
		id, ok := n.(*parser.Identifier)
		if !ok || !stable {
			return
		}
		t, isConst, found := c.env.Resolve(id.Value)
		if !found || isConst || c.stableParams[id.Value] {
			return
		}
		if obj, ok := t.(*types.ObjectType); ok && obj.IsCallable() {
			return // a function declaration
		}
		stable = false
	})
	return stable
}

// testsConstantRef reports whether what cond narrows cannot be written
// through another reference between the const and its use: `o.x` must be
// readonly, unless it is the discriminant that narrows o (tsc's
// isConstantReference). An `&&` or `||` passes when one of its sides does.
func (c *Checker) testsConstantRef(cond parser.Expression) bool {
	ref := cond
	switch e := cond.(type) {
	case *parser.PrefixExpression:
		if e.Operator == "!" {
			return c.testsConstantRef(e.Right)
		}
	case *parser.InfixExpression:
		switch e.Operator {
		case "&&", "||":
			return c.testsConstantRef(e.Left) || c.testsConstantRef(e.Right)
		case "in":
			ref = e.Right
		default:
			ref = e.Left
			if object, _, _, ok := discriminantAccess(ref); !ok || object == nil {
				if _, isTypeof := ref.(*parser.TypeofExpression); !isTypeof {
					ref = e.Right
				}
			}
		}
	}
	if typeof, ok := ref.(*parser.TypeofExpression); ok {
		return c.constantRef(typeof.Operand)
	}
	object, _, _, ok := discriminantAccess(ref)
	if !ok || c.constantRef(ref) {
		return true
	}
	t := object.GetComputedType()
	if t == nil {
		return true
	}
	_, isUnion := c.apparentType(types.RemoveNullishTypes(t)).(*types.UnionType)
	return isUnion && c.constantRef(object)
}

// constantRef reports whether every member access in ref is of a readonly
// property.
func (c *Checker) constantRef(ref parser.Expression) bool {
	object, name, _, ok := discriminantAccess(ref)
	if !ok {
		return true
	}
	t := object.GetComputedType()
	return t == nil || c.isReadonlyProperty(types.RemoveNullishTypes(t), name, 0) && c.constantRef(object)
}

// resolveAliasedCondition replaces `ok` (or `!ok`) by the condition `ok` was
// initialised with when it can be relied on, and otherwise returns cond.
func (c *Checker) resolveAliasedCondition(cond parser.Expression) parser.Expression {
	return c.resolveAliasedConditionDepth(cond, 0)
}

func (c *Checker) resolveAliasedConditionDepth(cond parser.Expression, depth int) parser.Expression {
	if depth > 4 || len(c.constAliases) == 0 {
		return cond
	}
	switch e := cond.(type) {
	case *parser.Identifier:
		_, isConst, found := c.env.Resolve(e.Value)
		if !found || !isConst {
			return cond
		}
		init, ok := c.constAliases[e.Value]
		if !ok || !c.conditionReferencesStable(init) || !c.testsConstantRef(init) {
			return cond
		}
		return c.resolveAliasedConditionDepth(init, depth+1)
	case *parser.PrefixExpression:
		if e.Operator != "!" {
			return cond
		}
		if _, ok := e.Right.(*parser.Identifier); !ok {
			return cond
		}
		inner := c.resolveAliasedConditionDepth(e.Right, depth+1)
		if inner == e.Right {
			return cond
		}
		return &parser.PrefixExpression{Token: e.Token, Operator: "!", Right: inner}
	}
	return cond
}
