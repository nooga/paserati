package checker

import "github.com/nooga/paserati/pkg/types"

// constructSigsOf returns the construct signatures of t's apparent type: a
// type parameter's are its constraint's.
func (c *Checker) constructSigsOf(t types.Type) []*types.Signature {
	if tp, ok := t.(*types.TypeParameterType); ok {
		t = c.baseConstraint(tp, 0)
	}
	if obj, ok := types.GetEffectiveType(t).(*types.ObjectType); ok {
		return obj.ConstructSigs()
	}
	return nil
}

// isMixinConstructorSigs reports whether sigs are those of a mixin
// constructor: one non-generic `new (...args: any[]) => X` (tsc's
// isMixinConstructorType).
func isMixinConstructorSigs(sigs []*types.Signature) bool {
	if len(sigs) != 1 {
		return false
	}
	s := sigs[0]
	if len(s.TypeParameters) > 0 || len(s.ParameterTypes) != 0 || s.RestParameterType == nil {
		return false
	}
	rest := s.RestParameterType
	if rest == types.Any {
		return true
	}
	if arr, ok := rest.(*types.ArrayType); ok && arr.ElementType == types.Any {
		return true
	}
	return false
}

// intersectionConstructor is the constructor an intersection of constructor
// types stands for, as tsc's resolveIntersectionTypeMembers builds it: the
// construct signatures of its members, where a mixin constructor's
// (`new (...args: any[]) => A`) are dropped and A is mixed into the return
// type of every other one. It returns nil when no member has a construct
// signature.
func (c *Checker) intersectionConstructor(it *types.IntersectionType) *types.ObjectType {
	sigsOf := make([][]*types.Signature, len(it.Types))
	mixin := make([]bool, len(it.Types))
	ctorCount, mixinCount := 0, 0
	for i, m := range it.Types {
		sigsOf[i] = c.constructSigsOf(m)
		if len(sigsOf[i]) > 0 {
			ctorCount++
		}
		if isMixinConstructorSigs(sigsOf[i]) {
			mixin[i] = true
			mixinCount++
		}
	}
	if ctorCount == 0 {
		return nil
	}
	if mixinCount == ctorCount {
		for i := range mixin {
			if mixin[i] {
				mixin[i] = false
				mixinCount--
				break
			}
		}
	}
	var result *types.ObjectType
	for i, sigs := range sigsOf {
		if mixin[i] {
			continue
		}
		for _, s := range sigs {
			if mixinCount > 0 {
				parts := make([]types.Type, 0, mixinCount+1)
				for j := range it.Types {
					if j == i {
						parts = append(parts, s.ReturnType)
					} else if mixin[j] {
						parts = append(parts, sigsOf[j][0].ReturnType)
					}
				}
				cp := *s
				cp.ReturnType = types.NewIntersectionType(parts...)
				s = &cp
			}
			if result == nil {
				result = types.NewConstructorType(s)
			} else {
				result.WithConstructSignature(s)
			}
		}
	}
	return result
}

// wireBasesInProgress gives the classes whose base was itself being checked
// (it was what asked for them: `namespace P { class Base { q(): Q.Sub } }`,
// `namespace Q { class Sub extends P.Base {} }`) that base. A generic one's
// instantiations made meanwhile are given its members again.
func (c *Checker) wireBasesInProgress() {
	saved := c.env
	checks := c.basesInProgress
	c.basesInProgress = nil
	for _, check := range checks {
		c.env = check.env
		c.handleClassInheritance(check.instance, check.base)
		for g := range c.instCache.complete {
			if g.Body == types.Type(check.instance) {
				c.refillInstances(g)
			}
		}
	}
	c.env = saved
	// What is still in progress never ends: a class extending itself.
	c.basesInProgress = nil
}

// wireDeferredClassBases gives a class whose base names a top-level binding
// declared after it (`const Mixed = Tagged(Base); class C extends Mixed`) its
// base, once Pass 2 has declared the binding: its initializer is inferred on
// demand, before the class's method bodies are checked.
func (c *Checker) wireDeferredClassBases() {
	saved := c.env
	for i := range c.deferredHeritageChecks {
		check := &c.deferredHeritageChecks[i]
		if check.instance == nil {
			continue
		}
		if check.base != nil {
			c.env = check.env
			var t types.Type
			// Bindings the expression reads are inferred on demand too.
			c.eagerPendingInits = true
			c.speculate(func() {
				c.visit(check.base)
				t = check.base.GetComputedType()
			})
			c.eagerPendingInits = false
			if t == nil || t == types.Any {
				if c.awaitingBase == nil {
					c.awaitingBase = map[*types.ObjectType]bool{}
				}
				c.awaitingBase[check.instance] = true
				continue
			}
			c.handleClassInheritance(check.instance, check.base)
			delete(c.awaitingBase, check.instance)
			check.instance = nil
			continue
		}
		name := check.expr.Value
		t, _, found := check.env.Resolve(name)
		if !found {
			continue
		}
		if t == types.Any {
			c.env = check.env
			// Bindings its initializer reads are inferred on demand too.
			c.eagerPendingInits = true
			c.inferPendingForTypeof(name)
			c.eagerPendingInits = false
			t, _, _ = check.env.Resolve(name)
		}
		if t == nil || t == types.Any {
			if c.awaitingBase == nil {
				c.awaitingBase = map[*types.ObjectType]bool{}
			}
			c.awaitingBase[check.instance] = true
			continue
		}
		c.env = check.env
		c.handleClassInheritance(check.instance, check.expr)
		delete(c.awaitingBase, check.instance)
		check.instance = nil
	}
	c.env = saved
}

// runDeferredMethodBody checks the method bodies of a class deferred from
// Pass 1, in the environment the class was processed in.
func (c *Checker) runDeferredMethodBody(deferred deferredMethodBodyCheck) {
	// Restore the environment that was active during class processing
	// (includes type parameters for generic classes)
	c.env = deferred.env
	if deferred.run != nil {
		deferred.run()
		return
	}
	c.strictDeferredMethodBodies = deferred.strict
	c.currentClassContext = deferred.classContext
	c.checkMethodBodiesInInstance(deferred.className, deferred.body, deferred.instanceType)
	c.currentClassContext = nil
	c.strictDeferredMethodBodies = false
}

// runPostponedMethodBodies wires the bases that waited for Pass 3 (a const
// initialized by a call of a function whose return type its body gives)
// and checks the method bodies of their classes. In a JS file a base may be a
// property the statements of Pass 5 assign (`UI.Element = class { ... }`):
// unless final is set, classes whose base is still unknown then keep waiting.
func (c *Checker) runPostponedMethodBodies(globalEnv *Environment, final bool) {
	if len(c.awaitingBase) == 0 && len(c.postponedMethodBodies) == 0 {
		return
	}
	c.wireDeferredClassBases()
	waiting := c.awaitingBase
	if final || !c.jsSource {
		waiting = nil
	}
	var postponed []deferredMethodBodyCheck
	for _, deferred := range c.postponedMethodBodies {
		if waiting[deferred.instanceType] {
			postponed = append(postponed, deferred)
			continue
		}
		c.runDeferredMethodBody(deferred)
	}
	c.postponedMethodBodies = postponed
	c.awaitingBase = waiting
	c.env = globalEnv
}

// intersectionInstanceParts lists the object members of the intersection a
// constructor's first construct signature returns, or nil when it returns
// anything else.
func intersectionInstanceParts(ctor *types.ObjectType) []types.Type {
	if ctor == nil || len(ctor.ConstructSigs()) == 0 {
		return nil
	}
	it, ok := ctor.ConstructSigs()[0].ReturnType.(*types.IntersectionType)
	if !ok {
		return nil
	}
	var parts []types.Type
	for _, m := range it.Types {
		if obj, ok := types.GetEffectiveType(m).(*types.ObjectType); ok {
			parts = append(parts, obj)
		}
	}
	return parts
}

// discriminatedInferenceTarget narrows a union of object types to the
// members whose discriminant (a property every member has with a literal
// type) matches the object argument's literal value for it. It returns nil
// when the argument discriminates nothing or matches every member.
func discriminatedInferenceTarget(target *types.UnionType, arg types.Type) types.Type {
	argObj, ok := arg.(*types.ObjectType)
	if !ok || len(target.Types) < 2 {
		return nil
	}
	members := make([]*types.ObjectType, len(target.Types))
	for i, m := range target.Types {
		obj, ok := types.GetEffectiveType(m).(*types.ObjectType)
		if !ok {
			return nil
		}
		members[i] = obj
	}
	for _, name := range argObj.PropertyNames() {
		argLit, ok := argObj.Props()[name].(*types.LiteralType)
		if !ok {
			continue
		}
		var kept []types.Type
		discriminant := true
		for i, m := range members {
			lit, ok := m.Props()[name].(*types.LiteralType)
			if !ok {
				discriminant = false
				break
			}
			if lit.Equals(argLit) {
				kept = append(kept, target.Types[i])
			}
		}
		if !discriminant || len(kept) == 0 || len(kept) == len(target.Types) {
			continue
		}
		if len(kept) == 1 {
			return kept[0]
		}
		return types.NewUnionType(kept...)
	}
	return nil
}
