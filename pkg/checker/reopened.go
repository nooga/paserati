package checker

import (
	"slices"

	"github.com/nooga/paserati/pkg/parser"
	"github.com/nooga/paserati/pkg/types"
)

// An interface copies the members of those it extends when it is declared. A
// later declaration of a base, perhaps in another file, adds to the base in
// place, and what it adds has to reach the interfaces that extend it already:
// `declare global { namespace Express { interface Request { user?: User } } }`
// adds user to the Request<P> of express-serve-static-core, which extends the
// global Express.Request.

// derivation is one interface copying the members of another.
type derivation struct{ base, derived *types.ObjectType }

// inheritedParts is what an interface has only from its base, of what another
// declaration of the base may change.
type inheritedParts struct {
	names []string
	// call and construct are the derived interface's signatures without the
	// base's; signatures tells that they are known.
	signatures      bool
	call, construct []*types.Signature
}

// recordDeclaration notes that node declares the interface iface, or the
// generic interface with the body iface.
func (c *Checker) recordDeclaration(node *parser.InterfaceDeclaration, iface *types.ObjectType) {
	g := c.sharedGlobals
	if g == nil {
		return
	}
	g.mu.Lock()
	defer g.mu.Unlock()
	if g.declarations == nil {
		g.declarations = map[*types.ObjectType][]*parser.InterfaceDeclaration{}
	}
	g.declarations[iface] = append(g.declarations[iface], node)
}

// onlyInherits reports whether the interface iface, which extends one other,
// has the member name from that. (With more, which one it is from is not
// known.) A class merged into iface may declare it.
func (c *Checker) onlyInherits(iface *types.ObjectType, name string) bool {
	extends := 0
	for _, node := range c.sharedGlobals.declarations[iface] {
		extends += len(node.Extends)
		for _, prop := range node.Properties {
			if prop.IsComputedProperty || prop.Name != nil && prop.Name.Value == name {
				return false
			}
		}
	}
	return extends == 1 && iface.ClassMeta == nil
}

// reopening is called before node, another declaration of the interface iface
// (or generic interface with the body iface), adds to it. The function it
// returns passes on what node added to the interfaces that extend iface.
func (c *Checker) reopening(node *parser.InterfaceDeclaration, iface *types.ObjectType) func() {
	if c.sharedGlobals == nil {
		return func() {}
	}
	c.recordDeclaration(node, iface)
	var names []string
	signatures := false
	for _, prop := range node.Properties {
		switch {
		case prop.IsIndexSignature, prop.IsConstructorSignature, prop.Name == nil && !prop.IsComputedProperty:
			signatures = true
		case prop.Name != nil && iface.Props()[prop.Name.Value] != nil:
			names = append(names, prop.Name.Value)
		}
	}
	var inherited map[derivation]inheritedParts
	if signatures || len(names) > 0 {
		inherited = map[derivation]inheritedParts{}
		c.collectInherited(iface, names, signatures, inherited, map[*types.ObjectType]bool{})
	}
	return func() { c.passOnReopened(iface, inherited) }
}

// collectInherited notes in out, for whatever inherits from base, which of
// names it does not declare itself, and its own signatures if asked for.
func (c *Checker) collectInherited(base *types.ObjectType, names []string, signatures bool, out map[derivation]inheritedParts, seen map[*types.ObjectType]bool) {
	if seen[base] {
		return
	}
	seen[base] = true
	for _, derived := range c.sharedGlobals.derived[base] {
		if derived == base {
			continue
		}
		var parts inheritedParts
		for _, name := range names {
			if t := base.UnboundProperty(name); t != nil && (derived.UnboundProperty(name) == t || c.onlyInherits(derived, name)) {
				parts.names = append(parts.names, name)
			}
		}
		if signatures {
			from, to := base.UnboundView(), derived.UnboundView()
			var all1, all2 bool
			parts.call, all1 = withoutSignatures(to.CallSigs(), from.CallSigs())
			parts.construct, all2 = withoutSignatures(to.ConstructSigs(), from.ConstructSigs())
			parts.signatures = all1 && all2
		}
		out[derivation{base, derived}] = parts
		c.collectInherited(derived, names, signatures, out, seen)
	}
	if g := c.instCache.genericOf(base); g != nil {
		for _, inst := range c.instCache.instancesOf(g) {
			c.collectInherited(inst, names, signatures, out, seen)
		}
	}
}

// withoutSignatures is sigs without those of base. all reports whether every
// one of base's was there.
func withoutSignatures(sigs, base []*types.Signature) (own []*types.Signature, all bool) {
	for _, sig := range sigs {
		if !slices.Contains(base, sig) {
			own = append(own, sig)
		}
	}
	return own, len(sigs)-len(own) >= len(base)
}

// passOnReopened gives the interfaces that extend iface what another
// declaration of it, or a base it waited for, has added.
func (c *Checker) passOnReopened(iface *types.ObjectType, inherited map[derivation]inheritedParts) {
	if c.sharedGlobals == nil {
		return
	}
	if len(c.sharedGlobals.derived[iface]) == 0 && c.instCache.genericOf(iface) == nil {
		return
	}
	c.passOnMembers(iface, inherited, map[types.Type]bool{})
}

// passOnMembers gives what inherits from the interface or class instance t,
// and the instances of a generic one, the members added to it. inherited says
// which of the members that were there already may have changed.
func (c *Checker) passOnMembers(t types.Type, inherited map[derivation]inheritedParts, seen map[types.Type]bool) {
	if seen[t] {
		return
	}
	seen[t] = true
	switch tt := t.(type) {
	case *types.GenericType:
		c.refillInstances(tt)
		for _, inst := range c.instCache.instancesOf(tt) {
			c.passOnMembers(inst, inherited, seen)
		}
	case *types.ObjectType:
		if c.sharedGlobals != nil {
			for _, derived := range slices.Clone(c.sharedGlobals.derived[tt]) {
				if derived == tt {
					continue
				}
				added := inheritMissing(tt, derived)
				if parts, ok := inherited[derivation{tt, derived}]; ok && c.inheritAgain(tt, derived, parts) || added {
					c.passOnMembers(derived, inherited, seen)
				}
			}
		}
		if g := c.instCache.genericOf(tt); g != nil {
			c.passOnMembers(g, inherited, seen)
		}
	}
}

// inheritAgain replaces what derived has only from base, parts, by what base
// has now. It reports whether there was anything.
func (c *Checker) inheritAgain(base, derived *types.ObjectType, parts inheritedParts) bool {
	if len(parts.names) == 0 && !parts.signatures {
		return false
	}
	template := derived.HoldsThisUnbound() || len(derived.GenericArgs) > 0
	view := base.UnboundView()
	derived.UnbindSignatures()
	for _, name := range parts.names {
		derived.SetInterfaceProperty(name, view.Props()[name], inheritedMemberMentionsThis(view, name), template)
	}
	if parts.signatures {
		derived.Materialize()
		derived.CallSignatures = appendNewSignatures(parts.call, view.CallSigs())
		derived.ConstructSignatures = appendNewSignatures(parts.construct, view.ConstructSigs())
		derived.IndexSignatures = inheritIndexSignatures(derived.IndexSigs(), []*types.ObjectType{view})
	}
	if template || c.instCache.genericOf(derived) != nil {
		noteThisSignatures(derived, true)
	} else {
		c.bindInterfaceThis(derived)
	}
	return true
}
