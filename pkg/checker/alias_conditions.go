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

// aliasScope are the const aliases of a function, or of the program, which
// hide those of the same names around it.
type aliasScope struct {
	outer    *aliasScope
	found    map[string]parser.Expression
	declared map[string]bool
}

// lookup is the initializer of the const name, as collectConstAliases has it.
func (s *aliasScope) lookup(name string) (parser.Expression, bool) {
	for ; s != nil; s = s.outer {
		if init, ok := s.found[name]; ok {
			return init, true
		}
		if s.declared[name] {
			return nil, false
		}
	}
	return nil, false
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
		c.constAliases = &aliasScope{outerAliases, own, declared}
	}
	outerLocals := c.stableLocals
	c.stableLocals = c.withStableLocals(outerParams, params, body)
	return func() { c.stableParams, c.constAliases, c.stableLocals = outerParams, outerAliases, outerLocals }
}

// withStableLocals are the variables nothing assigns in the function with the
// given parameters and body: those of the functions around it (outerParams are
// the parameters of the innermost) and what it declares with let or as a catch
// clause's.
func (c *Checker) withStableLocals(outerParams map[string]bool, params []*parser.Parameter, body parser.Node) *stableScope {
	stable := make(map[string]bool, len(outerParams))
	maps.Copy(stable, outerParams)
	for _, p := range params {
		if p != nil && p.Name != nil {
			stable[p.Name.Value] = false // shadowed
		}
	}
	written := map[string]bool{}
	mark := markSyntacticWrite(written)
	forEachDescendant(body, func(n parser.Node) {
		switch n := n.(type) {
		case *parser.LetStatement:
			for _, name := range parser.DeclaredNames(n) {
				stable[name] = true
			}
		case *parser.TryStatement:
			if n.CatchClause != nil {
				if name, ok := n.CatchClause.Parameter.(*parser.Identifier); ok {
					stable[name.Value] = true
				}
			}
		case *parser.AssignmentExpression:
			if name, ok := n.Left.(*parser.Identifier); ok {
				written[name.Value] = true
			}
		case *parser.UpdateExpression:
			if name, ok := n.Argument.(*parser.Identifier); ok {
				written[name.Value] = true
			}
		default:
			mark(n)
		}
	})
	for name := range written {
		stable[name] = false
	}
	return &stableScope{c.stableLocals, stable}
}

// stableScope says of the variables a function names whether nothing assigns
// them; outer does of the others.
type stableScope struct {
	outer  *stableScope
	stable map[string]bool
}

func (s *stableScope) has(name string) bool {
	for ; s != nil; s = s.outer {
		if stable, ok := s.stable[name]; ok {
			return stable
		}
	}
	return false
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
		t, _, found := c.env.Resolve(id.Value)
		if !found || c.neverReassigned(id.Value) {
			return
		}
		if obj, ok := t.(*types.ObjectType); ok && (obj.IsCallable() || len(obj.ConstructSigs()) > 0) {
			return // a function or class declaration
		}
		stable = false
	})
	return stable
}

// neverReassigned reports whether name is a const, or a parameter or variable
// in scope that nothing assigns after its declaration.
func (c *Checker) neverReassigned(name string) bool {
	if _, isConst, found := c.env.Resolve(name); found && isConst || c.stableParams[name] || c.stableLocals.has(name) {
		return true
	}
	_, ok := c.destructured(name)
	return ok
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

// noteConstInitializers records the initializers of a const statement with the
// scope that declares its names.
func (c *Checker) noteConstInitializers(node *parser.ConstStatement) {
	for _, d := range node.Declarations {
		if d == nil || d.Name == nil || d.Value == nil || d.TypeAnnotation != nil {
			continue
		}
		if c.env.constInitializers == nil {
			c.env.constInitializers = map[string]parser.Expression{}
		}
		c.env.constInitializers[d.Name.Value] = d.Value
		c.noteDiscriminantConst(d.Name.Value, d.Value)
	}
}

// constInitializer is what the unannotated const name in scope was
// initialised with.
func (c *Checker) constInitializer(name string) (parser.Expression, bool) {
	for e := c.env; e != nil; e = e.outer {
		if init, ok := e.constInitializers[name]; ok {
			return init, true
		}
		if _, declared := e.symbols[name]; declared && (e.declares || e.isFunctionScope) {
			break
		}
	}
	init, ok := c.constAliases.lookup(name)
	return init, ok
}

// aliasedConditionEnv narrows by the condition the const name was initialised
// with holding, or not: `const ok = id !== undefined; if (ok)`. nil if name is
// not such a const or that says nothing.
func (c *Checker) aliasedConditionEnv(holds bool, name string) *Environment {
	const maxDepth = 5 // as tsc's
	if c.aliasDepth >= maxDepth {
		return nil
	}
	_, isConst, found := c.env.Resolve(name)
	if !found || !isConst {
		return nil
	}
	init, ok := c.constInitializer(name)
	if !ok {
		return nil
	}
	switch init.(type) {
	case *parser.InfixExpression, *parser.PrefixExpression, *parser.CallExpression, *parser.Identifier,
		*parser.MemberExpression, *parser.IndexExpression, *parser.OptionalChainingExpression:
	default:
		return nil // not a condition
	}
	init = c.stableCondition(init, holds)
	if init == nil {
		return nil
	}
	c.aliasDepth++
	defer func() { c.aliasDepth-- }()
	if holds {
		return c.applyTypeNarrowingWithFallback(init)
	}
	return c.invertedConditionEnv(init)
}

// stableCondition is what still counts of cond, evaluated earlier, holding
// or not: the parts whose variables cannot have changed since. nil if nothing
// does.
func (c *Checker) stableCondition(cond parser.Expression, holds bool) parser.Expression {
	switch e := cond.(type) {
	case *parser.PrefixExpression:
		if e.Operator != "!" {
			break
		}
		operand := c.stableCondition(e.Right, !holds)
		if operand == nil || operand == e.Right {
			break
		}
		return &parser.PrefixExpression{Token: e.Token, Operator: e.Operator, Right: operand}
	case *parser.InfixExpression:
		if e.Operator != "&&" && e.Operator != "||" {
			break
		}
		left, right := c.stableCondition(e.Left, holds), c.stableCondition(e.Right, holds)
		switch {
		case left != nil && right != nil:
			if left == e.Left && right == e.Right {
				return e
			}
			return &parser.InfixExpression{Token: e.Token, Left: left, Operator: e.Operator, Right: right}
		case (e.Operator == "&&") != holds:
			return nil // either side may be why
		case left != nil:
			return left
		default:
			return right
		}
	}
	if !c.conditionReferencesStable(cond) || !c.testsConstantRef(cond) {
		return nil
	}
	return cond
}

// resolveAliasedCondition replaces `ok` (or `!ok`) by the condition `ok` was
// initialised with when it can be relied on, and otherwise returns cond.
func (c *Checker) resolveAliasedCondition(cond parser.Expression) parser.Expression {
	return c.resolveAliasedConditionDepth(cond, 0)
}

func (c *Checker) resolveAliasedConditionDepth(cond parser.Expression, depth int) parser.Expression {
	if depth > 4 {
		return cond
	}
	switch e := cond.(type) {
	case *parser.Identifier:
		_, isConst, found := c.env.Resolve(e.Value)
		if !found || !isConst {
			return cond
		}
		init, ok := c.constInitializer(e.Value)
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
