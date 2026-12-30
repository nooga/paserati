package checker

import (
	"github.com/nooga/paserati/pkg/parser"
	"github.com/nooga/paserati/pkg/types"
)

// A class may extend a class of a module in an import cycle that has not
// defined it yet. It is checked with an any base, as one extending a variable
// declared later is, and gets the real one with the interfaces that wait
// (SettleHeritages).

// cycleClassBase is a class waiting for its base.
type cycleClassBase struct {
	instance *types.ObjectType
	base     parser.Expression
	env      *Environment
	// constructor is the class's constructor, once made; implicit tells that
	// it takes the arguments of the base's.
	constructor *types.ObjectType
	implicit    bool
}

// deferCycleClassBase queues base, the extends clause of the class instance
// is an instance of, if it names a class still awaited from a cycle.
func (c *Checker) deferCycleClassBase(instance *types.ObjectType, base parser.Expression) {
	if !c.baseAwaitsCycle(base) {
		return
	}
	for _, b := range c.cycleClassBases {
		if b.instance == instance {
			return
		}
	}
	c.cycleClassBases = append(c.cycleClassBases, &cycleClassBase{instance: instance, base: base, env: c.env})
	instance.AwaitsBases = true
	c.instCache.awaiting[instance]++
}

func (c *Checker) baseAwaitsCycle(base parser.Expression) bool {
	var name *parser.Identifier
	switch e := base.(type) {
	case *parser.Identifier:
		name = e
	case *parser.GenericTypeRef:
		if e.Qualifier == nil {
			name = e.Name
		}
	}
	if name == nil {
		return false
	}
	t, found := c.env.ResolveType(name.Value)
	return found && c.awaitsCycleImport(name.Value, t)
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

// settleCycleClassBases gives the waiting classes the bases that are defined
// by now, all of them with force, and reports whether there were any.
func (c *Checker) settleCycleClassBases(force bool) (progress bool) {
	pending := c.cycleClassBases
	c.cycleClassBases = nil
	saved := c.env
	defer func() { c.env = saved }()
	for _, b := range pending {
		c.env = b.env
		if !force && c.baseAwaitsCycle(b.base) {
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
		for g := range c.instCache.complete {
			if g.Body == types.Type(b.instance) || b.constructor != nil && g.Body == types.Type(b.constructor) {
				c.refillInstances(g)
			}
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
