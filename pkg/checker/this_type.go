package checker

import (
	"github.com/nooga/paserati/pkg/types"
)

// Binding the `this` of interface members to the receiver they are used on.
// See types.ThisMembers for how an interface holds them: its own members have
// it bound to the interface, and for any other receiver they are substituted
// afresh from their unbound forms, as tsc instantiates a declared type's
// members with a this argument (getTypeWithThisArgument).

// thisInDeclaration is what `this` resolves to inside the declaration of the
// interface iface.
func thisInDeclaration(iface *types.ObjectType) types.Type {
	return types.ThisParameter(iface)
}

// inheritedMemberMentionsThis reports whether the member name that an
// interface inherits from owner is typed with an unbound `this`.
func inheritedMemberMentionsThis(owner *types.ObjectType, name string) bool {
	if owner.IsClassInstance() {
		return types.MentionsTypeParameter(owner.Props()[name], types.PolymorphicThis)
	}
	return owner.PropertyMentionsThis(name)
}

// markThisSignatures flags sigs as declared with `this`.
func markThisSignatures(obj *types.ObjectType, sigs []*types.Signature) {
	if obj.IsClassInstance() {
		return
	}
	for _, sig := range sigs {
		sig.MentionsThis = true
	}
}

// noteThisSignatures records that some of obj's signatures mention `this`,
// if any does.
func noteThisSignatures(obj *types.ObjectType, template bool) {
	if obj.This != nil || obj.IsClassInstance() {
		return
	}
	for _, sigs := range [][]*types.Signature{obj.CallSigs(), obj.ConstructSigs()} {
		for _, sig := range sigs {
			if sig != nil && sig.MentionsThis {
				obj.NoteThis(template)
				return
			}
		}
	}
	for _, sig := range obj.IndexSigs() {
		if sig != nil && sig.MentionsThis {
			obj.NoteThis(template)
			return
		}
	}
}

// bindInterfaceThis binds the `this` in the members of the interface obj,
// whose declaration (or a merge into it) is done, to obj.
func (c *Checker) bindInterfaceThis(obj *types.ObjectType) {
	clear(c.thisViews)
	if obj.IsClassInstance() {
		return
	}
	noteThisSignatures(obj, false)
	if obj.This == nil || obj.HoldsThisUnbound() {
		return
	}
	subst := map[string]types.Type{"this": obj}
	visited := map[types.Type]types.Type{obj: obj}
	names := types.SortedPropertyNames(obj.This.Unbound)
	for _, name := range names {
		obj.Props()[name] = c.substituteTypesWithVisited(obj.This.Unbound[name], subst, visited)
	}
	// `size: this["items"]["length"]` is evaluated from members the first
	// round has only now bound.
	for _, name := range names {
		if isTypeOperator(obj.This.Unbound[name]) {
			obj.Props()[name] = c.substituteTypes(obj.This.Unbound[name], subst)
		}
	}
	bind := func(sigs []*types.Signature) []*types.Signature {
		out := make([]*types.Signature, len(sigs))
		for i, sig := range sigs {
			out[i] = sig
			if sig == nil || !sig.MentionsThis {
				continue
			}
			unbound, ok := obj.This.Signatures[sig]
			if !ok {
				unbound = sig
			}
			out[i] = c.substituteSignatures([]*types.Signature{unbound}, subst, visited)[0]
			obj.This.Signatures[out[i]] = unbound
		}
		return out
	}
	if len(obj.CallSigs()) > 0 {
		obj.CallSignatures = bind(obj.CallSigs())
	}
	if len(obj.ConstructSigs()) > 0 {
		obj.ConstructSignatures = bind(obj.ConstructSigs())
	}
	if sigs := obj.IndexSigs(); len(sigs) > 0 {
		out := make([]*types.IndexSignature, len(sigs))
		for i, sig := range sigs {
			out[i] = sig
			if sig == nil || !sig.MentionsThis {
				continue
			}
			unbound, ok := obj.This.Index[sig]
			if !ok {
				unbound = sig
			}
			bound := *unbound
			bound.KeyType = c.substituteTypesWithVisited(unbound.KeyType, subst, visited)
			bound.ValueType = c.substituteTypesWithVisited(unbound.ValueType, subst, visited)
			out[i] = &bound
			obj.This.Index[&bound] = unbound
		}
		obj.IndexSignatures = out
	}
}

// isTypeOperator reports whether t is computed from the members of the types
// it mentions, rather than a structure holding them.
func isTypeOperator(t types.Type) bool {
	switch t.(type) {
	case *types.ObjectType, *types.GenericType, *types.TypeParameterType, *types.ArrayType, *types.InstantiatedType:
		return false
	}
	return true
}

// interfaceBody is the body of the generic interface g, or nil when g is
// anything else.
func interfaceBody(g *types.GenericType) *types.ObjectType {
	if g == nil || g.InstanceType != nil {
		return nil
	}
	body, ok := g.Body.(*types.ObjectType)
	if !ok || !body.IsInterface || body.IsClassInstance() {
		return nil
	}
	return body
}

// thisViewKey is an interface type and the receiver its `this` is bound to.
type thisViewKey struct {
	obj  *types.ObjectType
	this types.Type
}

// withThisArgument is t with the `this` of its members bound to receiver
// instead of to t, for reading members on behalf of receiver: a type
// parameter t constrains, an intersection t is part of, a class implementing
// t, or an interface extending it. t itself is returned when no member of it
// mentions `this`. A class keeps its members' `this` unbound (a member read
// binds it), so it is returned as it is.
func (c *Checker) withThisArgument(t, receiver types.Type) types.Type {
	return c.withThisFor(t, receiver, "")
}

// withThisFor is withThisArgument for reading the member name alone, or any
// member if name is "".
func (c *Checker) withThisFor(t, receiver types.Type, name string) types.Type {
	switch tt := t.(type) {
	case *types.GenericTypeAliasForwardReference:
		// A constraint naming an interface declared later.
		if inst := c.instantiateAliasReference(tt); inst != nil {
			if v := c.withThisFor(inst, receiver, name); v != inst {
				return v
			}
		}
	case *types.TypeAliasForwardReference:
		if tt.Resolve != nil {
			if r := tt.Resolve(); r != nil && r != t {
				if v := c.withThisFor(r, receiver, name); v != r {
					return v
				}
			}
		}
	case *types.IntersectionType:
		var parts []types.Type
		for i, m := range tt.Types {
			v := c.withThisFor(m, receiver, name)
			if v != m && parts == nil {
				parts = append(make([]types.Type, 0, len(tt.Types)), tt.Types[:i]...)
			}
			if parts != nil {
				parts = append(parts, v)
			}
		}
		if parts != nil {
			return &types.IntersectionType{Types: parts}
		}
	case *types.InstantiatedType:
		body := interfaceBody(tt.Generic)
		if !mentionsThisIn(body, name) || len(tt.TypeArguments) != len(tt.Generic.TypeParameters) {
			return t
		}
		if self, ok := tt.Substitute().(*types.ObjectType); ok {
			return c.interfaceView(self, body, tt.Generic, tt.TypeArguments, receiver)
		}
	case *types.ObjectType:
		if tt.IsClassInstance() || t == receiver {
			return t
		}
		if body := interfaceBody(tt.Instantiates); body != nil && body != tt && len(tt.GenericArgs) == len(tt.Instantiates.TypeParameters) {
			if !mentionsThisIn(body, name) {
				return t
			}
			return c.interfaceView(tt, body, tt.Instantiates, tt.GenericArgs, receiver)
		}
		if !mentionsThisIn(tt, name) {
			return t
		}
		if inst := tt.This.Instance; inst != nil {
			return c.withThisFor(inst, receiver, name)
		}
		return c.interfaceView(tt, tt, nil, nil, receiver)
	}
	return t
}

func mentionsThisIn(body *types.ObjectType, name string) bool {
	return body != nil && body.This != nil && (name == "" || body.This.Names[name])
}

// interfaceView is the members of the interface self with `this` bound to
// receiver: those of body, which instantiates generic with args when self is
// an instance, and is self otherwise.
func (c *Checker) interfaceView(self, body *types.ObjectType, generic *types.GenericType, args []types.Type, receiver types.Type) types.Type {
	key := thisViewKey{self, receiver}
	if v, ok := c.thisViews[key]; ok {
		return v
	}
	unbound := types.IsPolymorphicThis(receiver)
	source := body.UnboundView()
	view := source
	if !unbound || generic != nil {
		subst := map[string]types.Type{"this": receiver}
		if generic != nil {
			for i, p := range generic.TypeParameters {
				subst[p.Name] = args[i]
			}
		}
		view = &types.ObjectType{PropertyDocs: body.PropertyDocs, Doc: body.Doc, IsInterface: true}
		self.CopyDisplay(view, func(a types.Type) types.Type { return a })
		// A reference to the interface by name inside it is self, not the
		// view: only `this` is the receiver.
		c.substituteMembersLazily(source, view, subst, map[types.Type]types.Type{body: self, source: self})
		if unbound {
			view.This = &types.ThisMembers{Names: body.This.Names}
		}
	}
	if generic != nil && !c.instCache.complete[generic] || body.Pending {
		return view // its members are still being declared
	}
	if c.thisViews == nil || len(c.thisViews) > 1<<14 {
		c.thisViews = map[thisViewKey]types.Type{}
	}
	c.thisViews[key] = view
	return view
}

// inheritedView is what the interface derived inherits from base: base's
// members with their `this` left for derived to bind.
func (c *Checker) inheritedView(base, derived *types.ObjectType) *types.ObjectType {
	if view, ok := c.withThisArgument(base, thisInDeclaration(derived)).(*types.ObjectType); ok {
		return view
	}
	return base
}

// baseSeenFrom is base with its members' `this` bound as in those of the
// interface derived, for checking derived against it.
func (c *Checker) baseSeenFrom(base, derived *types.ObjectType) *types.ObjectType {
	if derived.HoldsThisUnbound() || derived.IsClassInstance() {
		return c.inheritedView(base, derived)
	}
	if view, ok := c.withThisArgument(base, derived).(*types.ObjectType); ok {
		return view
	}
	return base
}

// inheritMembers gives the interface derived the members of base, a type its
// extends clause names, except those skip reports. They are shared, not
// copied: only `this` in them is derived's own. template tells that derived
// is a generic interface's body, whose instances bind it. The view of base
// inherited from is returned, for its signatures.
func (c *Checker) inheritMembers(derived, base *types.ObjectType, template bool, skip func(name string) bool) *types.ObjectType {
	c.recordDerived(base, derived)
	c.keepClassBaseForAccess(derived, base)
	view := c.inheritedView(base, derived)
	if array := types.ArrayHeritage(view); array != nil && types.ArrayHeritage(derived) == nil {
		derived.Materialize()
		derived.BaseTypes = append(derived.Bases(), array)
	}
	forEachEffectiveMember(view, func(owner *types.ObjectType, name string) {
		if skip(name) {
			return
		}
		derived.SetInterfaceProperty(name, owner.Props()[name], inheritedMemberMentionsThis(owner, name), template)
		derived.SetPropertyDoc(name, owner.PropertyDoc(name))
		setReadonlyProperty(derived, name, owner.ReadOnlyProps()[name])
		if owner.StringKeyNames()[name] {
			derived.NoteStringKey(name)
		}
		if owner.OptionalProps()[name] {
			derived.OptionalProps()[name] = true
		}
	})
	return view
}

// instantiateInterface makes the instance of a generic interface's body with
// substitution, whose members have `this` bound to the instance. substitution
// gains that binding.
func (c *Checker) instantiateInterface(body *types.ObjectType, substitution map[string]types.Type) types.Type {
	substitution["this"] = nil
	mentions, _ := c.objectMayMention(body, substitution)
	if !mentions || body.Pending {
		delete(substitution, "this")
		return body
	}
	inst := &types.ObjectType{
		PropertyDocs:       body.PropertyDocs,
		Doc:                body.Doc,
		IsReflectIntrinsic: body.IsReflectIntrinsic,
		IsInterface:        true,
	}
	substitution["this"] = inst
	visited := map[types.Type]types.Type{body: inst}
	body.CopyDisplay(inst, func(a types.Type) types.Type { return c.substituteTypesWithVisited(a, substitution, visited) })
	c.substituteMembersLazily(body, inst, substitution, visited)
	return inst
}

// reinstantiate substitutes into typ, whose own members' `this` is not the
// one substitution binds (types.ObjectType.OwnsThis): only its type
// arguments can mention that one, so typ is instantiated again with them
// substituted rather than copied. It reports false when typ is no
// instantiation that can be made again.
func (c *Checker) reinstantiate(typ *types.ObjectType, substitution map[string]types.Type, visited map[types.Type]types.Type) (types.Type, bool) {
	g := typ.Instantiates
	if g == nil || typ.Pending || len(typ.GenericArgs) != len(g.TypeParameters) || !typ.IsClassInstance() && !c.genericClosed(g) {
		return nil, false
	}
	visited[typ] = typ
	args := make([]types.Type, len(typ.GenericArgs))
	changed := false
	for i, a := range typ.GenericArgs {
		args[i] = c.substituteTypesWithVisited(a, substitution, visited)
		changed = changed || args[i] != a
	}
	if !changed {
		return typ, true
	}
	return c.instantiateGenericType(g, args, nil), true
}

// bindReceiver replaces the `this` of a member's type, read from receiver, by
// receiver.
func (c *Checker) bindReceiver(t, receiver types.Type) types.Type {
	if t == nil || receiver == nil || !types.MentionsTypeParameter(t, types.PolymorphicThis) {
		return t
	}
	return c.substituteTypes(t, map[string]types.Type{"this": receiver})
}
