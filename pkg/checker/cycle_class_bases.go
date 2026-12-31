package checker

import (
	"github.com/nooga/paserati/pkg/parser"
	"github.com/nooga/paserati/pkg/types"
)

// A class may extend a class of a module in an import cycle that has not
// defined it yet. It is checked with an any base, as one extending a variable
// declared later is, and gets the real one with the interfaces that wait
// (SettleHeritages). So does one that extends an ambient class declared after
// it.

// cycleClassBase is a class waiting for its base.
type cycleClassBase struct {
	instance *types.ObjectType
	base     parser.Expression
	env      *Environment
	// constructor is the class's constructor, once made; implicit tells that
	// it takes the arguments of the base's.
	constructor *types.ObjectType
	implicit    bool
	// generics are the types of a generic class: its instance type's and its
	// constructor's.
	generics []*types.GenericType
}

// deferCycleClassBase queues base, the extends clause of the class instance
// is an instance of, if it names a class still awaited from a cycle, or one
// that waits for its own base. It reports whether it did.
func (c *Checker) deferCycleClassBase(instance *types.ObjectType, base parser.Expression) bool {
	if c.settlingClassBases || !c.classBaseWaits(instance, base) {
		return false
	}
	c.cycleClassBases = append(c.cycleClassBases, &cycleClassBase{instance: instance, base: base, env: c.env})
	instance.AwaitsBases = true
	c.instCache.awaiting[instance]++
	return true
}

func (c *Checker) classBaseWaits(instance *types.ObjectType, base parser.Expression) bool {
	if c.baseAwaitsCycle(base) || c.baseDeclaredLater(base) {
		return true
	}
	b := c.heritageBaseObject(base)
	return b != nil && b != instance && b.AwaitsBases
}

// baseDeclaredLater reports whether base names a `declare class` the file
// declares further down, which a class in a namespace above it extends
// (postcss: `namespace Node { class Node extends Node_ {} }`).
func (c *Checker) baseDeclaredLater(base parser.Expression) bool {
	name, ok := base.(*parser.Identifier)
	if !ok || !c.deferMethodBodies {
		return false
	}
	if _, _, found := c.env.Resolve(name.Value); found {
		return false
	}
	info := c.blockScopedInfoFor(name.Value)
	return info != nil && info.ambient && info.kind == bsClass
}

func (c *Checker) baseAwaitsCycle(base parser.Expression) bool {
	name := base
	if ref, ok := base.(*parser.GenericTypeRef); ok {
		name = ref.Name
		if ref.Qualifier != nil {
			name = ref.Qualifier
		}
	}
	for {
		member, ok := name.(*parser.MemberExpression)
		if !ok {
			break
		}
		name = member.Object // a class of an imported namespace
	}
	root, ok := name.(*parser.Identifier)
	if !ok {
		return false
	}
	t := c.baseType(base)
	return t != nil && c.awaitsCycleImport(root.Value, t)
}

// noteCycleClassConstructor records the constructor of a class that may wait
// for its base.
func (c *Checker) noteCycleClassConstructor(instance, constructor *types.ObjectType, body *parser.ClassBody) {
	for _, b := range c.cycleClassBases {
		if b.instance != instance {
			continue
		}
		b.constructor = constructor
		b.implicit = len(body.ConstructorSigs) == 0
		for _, m := range body.Methods {
			if m.Kind == "constructor" {
				b.implicit = false
			}
		}
	}
}

// noteCycleClassGenerics records the types of a generic class that may wait
// for its base.
func (c *Checker) noteCycleClassGenerics(instance *types.ObjectType, generics ...*types.GenericType) {
	for _, b := range c.cycleClassBases {
		if b.instance == instance {
			b.generics = generics
			if c.env.outer != nil && !c.env.outer.InGenericScope() {
				c.instCache.outside[generics[0]] = true
			}
		}
	}
}

// settleCycleClassBases gives the waiting classes the bases that are defined
// by now, all of them with force, and reports whether there were any.
func (c *Checker) settleCycleClassBases(force bool) (progress bool) {
	pending := c.cycleClassBases
	c.cycleClassBases = nil
	saved := c.env
	c.settlingClassBases = true
	defer func() { c.env, c.settlingClassBases = saved, false }()
	for _, b := range pending {
		c.env = b.env
		if !force && c.classBaseWaits(b.instance, b.base) {
			c.cycleClassBases = append(c.cycleClassBases, b)
			continue
		}
		progress = true
		c.handleClassInheritance(b.instance, b.base)
		if b.constructor != nil {
			c.rebaseConstructor(b)
		}
		if c.instCache.awaiting[b.instance]--; c.instCache.awaiting[b.instance] <= 0 {
			delete(c.instCache.awaiting, b.instance)
			b.instance.AwaitsBases = false
		}
		for _, g := range b.generics {
			delete(c.instCache.outside, g)
			c.completeGeneric(g)
			c.refillInstances(g)
		}
	}
	return progress
}

// rebaseConstructor makes b's constructor what it would be had the base been
// known: with its static members, and its parameters if the class has no
// constructor of its own.
func (c *Checker) rebaseConstructor(b *cycleClassBase) {
	ctor := b.constructor
	ctor.Materialize()
	var index []*types.IndexSignature
	for _, sig := range ctor.IndexSigs() {
		if sig != anyBaseIndexSignature {
			index = append(index, sig)
		}
	}
	ctor.IndexSignatures = index
	c.inheritStaticMembers(ctor, b.instance)
	if !b.implicit {
		return
	}
	abstract := len(ctor.ConstructSigs()) > 0 && ctor.ConstructSigs()[0].IsAbstract
	sigs := c.createConstructorSignatures(&parser.ClassBody{}, b.instance, true)
	for i, sig := range sigs {
		if sig.IsAbstract != abstract {
			cp := *sig
			cp.IsAbstract = abstract
			sigs[i] = &cp
		}
	}
	ctor.ConstructSignatures = sigs
}
