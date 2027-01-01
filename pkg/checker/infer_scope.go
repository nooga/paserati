package checker

import (
	"reflect"
	"slices"
	"sort"
	"strings"

	"github.com/nooga/paserati/pkg/parser"
	"github.com/nooga/paserati/pkg/types"
)

// collectInferNames lists the type parameters a conditional type's extends
// clause declares with `infer X`. They are in scope in the true branch only.
// lost are those written only inside a variadic tuple the tuple type cannot
// express, which nothing can be inferred to. It marks the clause's tuples as
// patterns.
func collectInferNames(node parser.Expression) (names, lost []string) {
	if node == nil {
		return nil, nil
	}
	seen := map[string]bool{}
	inLost := false
	lostSeen := map[string]bool{}
	visited := map[uintptr]bool{}
	var walk func(v reflect.Value)
	walk = func(v reflect.Value) {
		switch v.Kind() {
		case reflect.Interface:
			if !v.IsNil() {
				walk(v.Elem())
			}
		case reflect.Ptr:
			if v.IsNil() {
				return
			}
			elem := v.Elem()
			if elem.Kind() != reflect.Struct || !strings.HasSuffix(elem.Type().PkgPath(), "pkg/parser") {
				return
			}
			if visited[v.Pointer()] {
				return
			}
			visited[v.Pointer()] = true
			if ite, ok := v.Interface().(*parser.InferTypeExpression); ok {
				if inLost {
					lostSeen[ite.TypeParameter] = true
				} else if ite.TypeParameter != "" && !seen[ite.TypeParameter] {
					seen[ite.TypeParameter] = true
					names = append(names, ite.TypeParameter)
				}
				return
			}
			if tuple, ok := v.Interface().(*parser.TupleTypeExpression); ok {
				tuple.InPattern = true
				if tuple.Unmodelled && !inLost {
					inLost = true
					defer func() { inLost = false }()
				}
			}
			walk(elem)
		case reflect.Struct:
			for i := 0; i < v.NumField(); i++ {
				f := v.Field(i)
				if !f.CanInterface() {
					continue
				}
				// Skip computed type caches: they hold checker types, not syntax.
				if f.Type() == reflect.TypeOf((*types.Type)(nil)).Elem() {
					continue
				}
				walk(f)
			}
		case reflect.Slice:
			for i := 0; i < v.Len(); i++ {
				walk(v.Index(i))
			}
		}
	}
	walk(reflect.ValueOf(node))
	sort.Strings(names)
	for name := range lostSeen {
		if !seen[name] {
			lost = append(lost, name)
		}
	}
	return names, lost
}

// withInferScope resolves fn with the infer type parameters of extendsType
// bound as InferType placeholders, which type substitution replaces once the
// conditional type is evaluated.
func (c *Checker) withInferScope(extendsType parser.Expression, fn func()) {
	names, lost := collectInferNames(extendsType)
	if len(names) == 0 && len(lost) == 0 {
		fn()
		return
	}
	saved, outer := c.env, c.inferNames
	c.env = NewEnclosedEnvironment(saved)
	c.inferNames = append(outer[:len(outer):len(outer)], names...)
	for _, name := range names {
		c.env.DefineTypeAlias(name, &types.InferType{TypeParameter: name})
	}
	for _, name := range lost {
		// FIXME: the tuple itself is approximated by any[] (see
		// parser.TupleTypeExpression.Unmodelled), and so are its parts.
		c.env.DefineTypeAlias(name, types.Any)
	}
	defer func() { c.env, c.inferNames = saved, outer }()
	fn()
}

// resolveExtendsClause resolves the extends clause of a conditional type in
// the scope withInferScope made for it. What the conditional types around it
// infer is only mentioned there (see types.InferType.Outer).
func (c *Checker) resolveExtendsClause(clause parser.Expression, outer []string) types.Type {
	saved := c.env
	defer func() { c.env = saved }()
	for _, name := range outer {
		t, ok := saved.ResolveType(name)
		if !ok {
			continue
		}
		if it, ok := t.(*types.InferType); ok && !it.Outer && !slices.Contains(c.inferNames[len(outer):], name) {
			if c.env == saved {
				c.env = NewEnclosedEnvironment(saved)
			}
			mention := *it
			mention.Outer = true
			c.env.DefineTypeAlias(name, &mention)
		}
	}
	return c.resolveTypeAnnotation(clause)
}

// noteImpliedInferConstraint gives `infer X`, written as the argument for a
// type parameter constrained to constraint, that constraint: on the
// placeholder written and on the one the conditional's true branch names X
// by.
func (c *Checker) noteImpliedInferConstraint(it *types.InferType, constraint types.Type) {
	if it.Constraint == nil {
		it.Constraint = constraint
	}
	if t, ok := c.env.ResolveType(it.TypeParameter); ok {
		if scoped, ok := t.(*types.InferType); ok && scoped.Constraint == nil {
			scoped.Constraint = constraint
		}
	}
}
