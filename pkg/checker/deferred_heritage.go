package checker

import (
	"fmt"
	"slices"

	"github.com/nooga/paserati/pkg/errors"
	"github.com/nooga/paserati/pkg/modules"
	"github.com/nooga/paserati/pkg/parser"
	"github.com/nooga/paserati/pkg/types"
)

// An interface may extend an interface declared further down the file, or a
// member of a namespace declared further down (`interface EventEmitter<T>
// extends NodeJS.EventEmitter<T> {}` above @types/node's `declare global {
// namespace NodeJS { ... } }`). tsc binds every declaration before resolving
// any; Pass 1 here declares in source order, so such a base is resolved
// once Pass 1 is done, in the scope it was written in.

type deferredHeritage struct {
	node   *parser.InterfaceDeclaration
	index  int // of the base in node.Extends
	target *types.ObjectType
	env    *Environment
	// generic is the generic interface whose body target is: its instances
	// made meanwhile get the new members too.
	generic *types.GenericType
}

// deferUndeclaredBase queues the index'th base of node when it names an
// interface, class or namespace member not declared yet. It reports whether
// it did.
func (c *Checker) deferUndeclaredBase(node *parser.InterfaceDeclaration, index int, target *types.ObjectType, generic *types.GenericType) bool {
	expr := node.Extends[index]
	if c.resolvingDeferredHeritage || !c.baseNotDeclaredYet(expr) && !c.baseArgsAwait(expr, target, 0) {
		return false
	}
	c.deferredHeritages = append(c.deferredHeritages, deferredHeritage{node: node, index: index, target: target, env: c.env, generic: generic})
	target.AwaitsBases = true
	c.instCache.awaiting[target]++
	if generic != nil && c.env.outer != nil && !c.env.outer.InGenericScope() {
		c.instCache.outside[generic] = true
	}
	return true
}

// heritageResolved notes that a base of d's interface is in, or never will
// be. With the last one the interface is complete: what was computed from it
// may be evaluated now, and the instances of a generic one made meanwhile
// get the members they lack.
func (c *Checker) heritageResolved(d deferredHeritage) {
	if c.instCache.awaiting[d.target]--; c.instCache.awaiting[d.target] > 0 {
		return
	}
	delete(c.instCache.awaiting, d.target)
	d.target.AwaitsBases = false
	if d.generic != nil {
		delete(c.instCache.outside, d.generic)
		c.completeGeneric(d.generic)
		c.refillInstances(d.generic)
	}
	c.passOnReopened(d.target, nil)
}

// baseNotDeclaredYet reports whether the type reference expr names nothing
// declared so far: an unknown name (or one only pre-registered in Pass 0),
// or a namespace without the member yet.
func (c *Checker) baseNotDeclaredYet(expr parser.Expression) bool {
	if root := qualifierRoot(expr); root != nil {
		if _, found := c.env.ResolveTypeParameter(root.Value); found {
			return false
		}
		if rootType, found := c.env.ResolveType(root.Value); found {
			// A namespace declared already may still gain the member further
			// down (a global NodeJS namespace merged into by a later block).
			_, isNS := rootType.(*types.NamespaceType)
			base := c.resolveQualifiedTypeQuietly(qualifiedName(expr))
			isNS = isNS || c.env.ResolveQualifier(root.Value) != nil
			return isNS && base == nil && c.env.ResolveMergedNamespace(root.Value) == nil || notReached(base)
		}
		_, _, found := c.env.Resolve(root.Value)
		return !found
	}
	var name string
	switch e := expr.(type) {
	case *parser.Identifier:
		name = e.Value
	case *parser.GenericTypeRef:
		name = e.Name.Value
	default:
		return false
	}
	if _, found := c.env.ResolveTypeParameter(name); found {
		return false
	}
	if t, found := c.env.ResolveType(name); found {
		if c.awaitsCycleImport(name, t) {
			return true
		}
		return notReached(t)
	}
	_, _, found := c.env.Resolve(name)
	return !found
}

// awaitsCycleImport reports whether the type name names, t, is an import
// from a module in an import cycle that has not declared it yet.
func (c *Checker) awaitsCycleImport(name string, t types.Type) bool {
	if c.moduleEnv == nil {
		return false
	}
	if b, ok := c.moduleEnv.ImportedNames[name]; !ok || !b.Early {
		return false
	}
	switch tt := t.(type) {
	case *types.GenericTypeAliasForwardReference:
		if tt.Scope == nil {
			return false
		}
		// A class has a placeholder until it is defined.
		resolved, _ := tt.Scope(tt.AliasName)
		return resolved == types.Any || notReached(resolved)
	case *types.ObjectType:
		return tt.Incomplete()
	case *types.GenericType:
		return tt.AwaitsBases()
	}
	return false
}

// baseArgsAwait reports whether the type arguments of the base expr name, at
// any depth, a type other than target that is not complete: `extends
// Partial<Omit<RootConfig<...>, '$types'>>` before RootConfig is declared, or
// has all its bases, lacks members. So does an alias of such a type.
func (c *Checker) baseArgsAwait(expr parser.Expression, target *types.ObjectType, depth int) bool {
	if depth > 8 {
		return false
	}
	if c.heritageBaseObject(expr) == nil && c.computedFromIncomplete(c.baseType(expr), 0) {
		return true
	}
	ref, ok := expr.(*parser.GenericTypeRef)
	if !ok {
		return false
	}
	for _, arg := range ref.TypeArguments {
		if c.baseArgsAwait(arg, target, depth+1) {
			return true
		}
		if base := c.heritageBaseObject(arg); base != nil {
			if base != target && base.Incomplete() {
				return true
			}
		} else if id, ok := arg.(*parser.Identifier); ok {
			if t, found := c.env.ResolveType(id.Value); found && c.awaitsCycleImport(id.Value, t) {
				return true
			}
		} else if g, ok := arg.(*parser.GenericTypeRef); ok && g.Qualifier == nil {
			if t, found := c.env.ResolveType(g.Name.Value); found && c.awaitsCycleImport(g.Name.Value, t) {
				return true
			}
		}
	}
	return false
}

// computedFromIncomplete reports whether t, what an alias stands for, takes
// its members from an interface that is not complete.
func (c *Checker) computedFromIncomplete(t types.Type, depth int) bool {
	if depth > 8 {
		return false
	}
	switch tt := t.(type) {
	case *types.GenericType:
		return c.computedFromIncomplete(tt.Body, depth+1)
	case *types.MappedType:
		return c.computedFromIncomplete(tt.ConstraintType, depth+1) || c.computedFromIncomplete(tt.NameType, depth+1)
	case *types.ConditionalType:
		for _, part := range []types.Type{tt.CheckType, tt.ExtendsType, tt.TrueType, tt.FalseType} {
			if c.computedFromIncomplete(part, depth+1) {
				return true
			}
		}
		return false
	case *types.IntersectionType:
		return slices.ContainsFunc(tt.Types, func(m types.Type) bool { return c.computedFromIncomplete(m, depth+1) })
	}
	return c.mentionsUndeclared(t, 0)
}

// qualifierRoot is the leftmost name of a qualified type reference (N in
// N.M.T or N.M.T<X>), or nil when expr is not qualified.
func qualifierRoot(expr parser.Expression) *parser.Identifier {
	switch e := expr.(type) {
	case *parser.GenericTypeRef:
		if e.Qualifier == nil {
			return nil
		}
		return leftmostIdentifier(e.Qualifier)
	case *parser.MemberExpression:
		return leftmostIdentifier(e)
	}
	return nil
}

// qualifiedName is the qualified name of a type reference, without type
// arguments: N.M.T for N.M.T<X>.
func qualifiedName(expr parser.Expression) *parser.MemberExpression {
	switch e := expr.(type) {
	case *parser.GenericTypeRef:
		return &parser.MemberExpression{Object: e.Qualifier, Property: e.Name}
	case *parser.MemberExpression:
		return e
	}
	return nil
}

func leftmostIdentifier(expr parser.Expression) *parser.Identifier {
	for {
		switch e := expr.(type) {
		case *parser.Identifier:
			return e
		case *parser.MemberExpression:
			expr = e.Object
		default:
			return nil
		}
	}
}

// SettleHeritages gives the queued interfaces what their bases bring: the
// members they do not declare themselves, the base's call, construct and index
// signatures, and the TS2430 check against it. A base that waits for one of
// its own goes first, so an interface inherits from a complete one (ZString
// extends ZType<string> extends Base<string>, declared bottom up); so does
// what the base's type arguments name, which it may be computed from
// (`extends Partial<Options>`). It reports whether any was resolved: one in
// another module of an import cycle may have waited for it. How much of what
// still waits is resolved nevertheless is up to force.
func (c *Checker) SettleHeritages(force modules.HeritageForce) (progress bool) {
	progress = c.settleCycleClassBases(force == modules.ForceAll)
	pending := c.deferredHeritages
	c.deferredHeritages = nil
	if len(pending) == 0 {
		return progress
	}
	savedEnv, savedThis := c.env, c.currentThisType
	c.resolvingDeferredHeritage = true
	defer func() {
		c.env, c.currentThisType = savedEnv, savedThis
		c.resolvingDeferredHeritage = false
	}()
	for again := true; again; {
		again = false
		waiting := pending[:0]
		for _, d := range pending {
			c.env = d.env
			if c.heritageWaits(d, force) {
				waiting = append(waiting, d)
				continue
			}
			c.currentThisType = thisInDeclaration(d.target)
			c.inheritFromExpression(d)
			c.heritageResolved(d)
			again, progress = true, true
		}
		pending = waiting
	}
	c.deferredHeritages = pending
	return progress
}

// heritageWaits reports whether the base d names has to wait: it is not
// declared yet in another module of an import cycle, or it or what its type
// arguments name waits for a base itself.
func (c *Checker) heritageWaits(d deferredHeritage, force modules.HeritageForce) bool {
	if force == modules.ForceAll {
		return false
	}
	expr := d.node.Extends[d.index]
	if base := c.heritageBaseObject(expr); base != nil && base != d.target && base.Incomplete() {
		return true
	}
	if c.basesAwaitCycle(expr) && c.baseNotDeclaredYet(expr) {
		return true
	}
	return force == modules.ForceNone && c.baseArgsAwait(expr, d.target, 0)
}

// settleOwnHeritages is SettleHeritages for what waited for this module alone.
// A clause whose type arguments still wait may wait for another module.
func (c *Checker) settleOwnHeritages() {
	c.SettleHeritages(modules.ForceNone)
}

// inheritFromExpression resolves the base d waited for and inherits from it.
func (c *Checker) inheritFromExpression(d deferredHeritage) {
	expr := d.node.Extends[d.index]
	resolved := c.resolveTypeAnnotation(expr)
	if resolved == nil {
		return
	}
	base, ok := c.resolveExtendedInterfaceObjectType(resolved)
	if !ok || base == nil {
		if bases, valid := c.interfaceBaseObjects(resolved); valid {
			for _, b := range bases {
				c.inheritDeferredBase(d, b)
			}
		} else {
			c.reportInvalidInterfaceBase(expr, resolved)
		}
		return
	}
	c.inheritDeferredBase(d, base)
}

func (c *Checker) inheritDeferredBase(d deferredHeritage, base *types.ObjectType) {
	target := d.target
	target.UnbindSignatures()
	view := c.inheritMembers(target, base, d.generic != nil, func(name string) bool {
		if _, own := target.Props()[name]; own {
			return true
		}
		if target.ClassMeta != nil {
			// A class merged into the interface since (its instance type).
			target.ClassMeta.AddMember(name, types.AccessPublic, false, false)
		}
		return false
	})
	target.Materialize()
	target.IndexSignatures = inheritIndexSignatures(target.IndexSigs(), []*types.ObjectType{view})
	target.CallSignatures = appendNewSignatures(target.CallSigs(), view.CallSigs())
	target.ConstructSignatures = appendNewSignatures(target.ConstructSigs(), view.ConstructSigs())
	if d.generic != nil {
		noteThisSignatures(target, true)
	} else {
		c.bindInterfaceThis(target)
	}
	c.checkDeferredInterfaceExtends(d, base)
}

// checkDeferredInterfaceExtends is checkInterfaceExtends for one deferred
// base.
func (c *Checker) checkDeferredInterfaceExtends(d deferredHeritage, base *types.ObjectType) {
	node := d.node
	// A class merged into the interface since brings members of its own,
	// which are not the declaration's.
	if node.Name == nil || c.skipValidation() || d.target.ClassMeta != nil {
		return
	}
	if !redeclaresNonPublicMember(node, base) && c.isAssignableWithExpansion(membersView(d.target), membersView(c.baseSeenFrom(base, d.target))) {
		return
	}
	if ref, ok := node.Extends[d.index].(*parser.GenericTypeRef); ok && typeArgsReference(ref.TypeArguments, node.Name.Value) {
		return
	}
	c.addErrorAtStart(node.Name, errors.TS2430, fmt.Sprintf(
		"Interface '%s' incorrectly extends interface '%s'.", interfaceDisplayName(node), node.Extends[d.index].String()))
}

// basesAwaitCycle reports whether the base expr names an import still
// awaited from a module in an import cycle.
func (c *Checker) basesAwaitCycle(expr parser.Expression) bool {
	name := ""
	if root := qualifierRoot(expr); root != nil {
		name = root.Value
	} else if id, ok := expr.(*parser.Identifier); ok {
		name = id.Value
	} else if ref, ok := expr.(*parser.GenericTypeRef); ok {
		name = ref.Name.Value
	}
	if name == "" || c.moduleEnv == nil {
		return false
	}
	b, ok := c.moduleEnv.ImportedNames[name]
	return ok && b.Early
}

// heritageBaseObject is the interface (or generic interface's body) the base
// expr names, or nil.
func (c *Checker) heritageBaseObject(expr parser.Expression) *types.ObjectType {
	switch tt := c.baseType(expr).(type) {
	case *types.GenericType:
		obj, _ := tt.Body.(*types.ObjectType)
		return obj
	case *types.ObjectType:
		return tt
	}
	return nil
}

// baseType is what the name in the base expr stands for, type arguments left
// out, or nil.
func (c *Checker) baseType(expr parser.Expression) (t types.Type) {
	switch e := expr.(type) {
	case *parser.Identifier:
		t, _ = c.env.ResolveType(e.Value)
	case *parser.MemberExpression:
		t = c.resolveQualifiedTypeQuietly(e)
	case *parser.GenericTypeRef:
		if e.Qualifier != nil {
			t = c.resolveQualifiedTypeQuietly(qualifiedName(e))
		} else {
			t, _ = c.env.ResolveType(e.Name.Value)
		}
	}
	return t
}
