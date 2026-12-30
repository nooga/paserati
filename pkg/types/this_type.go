package types

// `this` in a type is a type parameter (PolymorphicThis) standing for the
// receiver, as tsc's thisType is.
//
// A class's members hold it unbound: a member read binds it. An interface's
// members are bound to the interface itself, which is what tsc's padding of a
// type reference with itself as the this argument comes to: whatever reads
// `Foo<X>`'s members sees Foo<X> for `this`. ThisMembers remembers which
// members mention `this` and what they are unbound, so that another receiver
// (an interface extending it, a type parameter it constrains, an intersection
// it is part of) takes the same members with its own `this`.

// ThisMembers are the members of an interface that mention `this`.
type ThisMembers struct {
	// Names are the properties whose types mention `this`.
	Names map[string]bool
	// Unbound holds those properties' types with `this` unbound. It is nil
	// when the object's own members are unbound: the body of a generic
	// interface, whose instances bind them, or a view made to be inherited.
	Unbound map[string]Type
	// Signatures and Index map a bound signature to its unbound form.
	Signatures map[*Signature]*Signature
	Index      map[*IndexSignature]*IndexSignature
	// Instance is set instead when the object is what an InstantiatedType
	// stands for: the unbound members are its generic's.
	Instance *InstantiatedType
}

// PropertyMentionsThis reports whether the own property name of an interface
// is declared with a type mentioning `this`.
func (ot *ObjectType) PropertyMentionsThis(name string) bool {
	return ot.This != nil && ot.This.Names[name]
}

// HoldsThisUnbound reports whether ot is an interface whose own members mention
// `this` unbound.
func (ot *ObjectType) HoldsThisUnbound() bool {
	return ot.This != nil && ot.This.Unbound == nil && ot.This.Instance == nil
}

// OwnsThis reports whether any `this` in ot's members is ot's own: ot is a
// class instance, or an interface whose members are bound. A substitution for
// the `this` of a type ot appears in reaches only ot's type arguments.
func (ot *ObjectType) OwnsThis() bool {
	return ot.IsClassInstance() || ot.IsInterface && !ot.HoldsThisUnbound()
}

// OnlyArgumentsMention reports whether the type parameters ot mentions, the
// `this` of what it appears in aside, are those its type arguments mention.
func (ot *ObjectType) OnlyArgumentsMention() bool {
	return ot.ClosedInstance || ot.OutsideGenerics && !ot.HoldsThisUnbound()
}

// UnboundProperty is the type of the own property name with `this` unbound.
func (ot *ObjectType) UnboundProperty(name string) Type {
	if ot.This != nil {
		if t, ok := ot.This.Unbound[name]; ok {
			return t
		}
	}
	return ot.Props()[name]
}

// SetInterfaceProperty sets a property of an interface to t, whose `this` is
// unbound if mentionsThis says it has any. template tells that ot holds its
// members unbound; otherwise the caller binds them once they are all there.
func (ot *ObjectType) SetInterfaceProperty(name string, t Type, mentionsThis, template bool) {
	ot.SetProperty(name, t)
	switch {
	case ot.IsClassInstance():
		// An interface merged into a class: a class's members are unbound.
	case mentionsThis:
		ot.NoteThis(template)
		ot.This.Names[name] = true
		if !template {
			ot.This.Unbound[name] = t
		}
	case ot.This != nil:
		delete(ot.This.Names, name)
		delete(ot.This.Unbound, name)
	}
}

// NoteThis records that members of the interface ot mention `this`.
func (ot *ObjectType) NoteThis(template bool) {
	if ot.This != nil {
		return
	}
	ot.This = &ThisMembers{Names: map[string]bool{}}
	if !template {
		ot.This.Unbound = map[string]Type{}
		ot.This.Signatures = map[*Signature]*Signature{}
		ot.This.Index = map[*IndexSignature]*IndexSignature{}
	}
}

// ReleaseThis unbinds the `this` of the interface ot for good: a class of the
// same name merges into it, and a class's members hold it unbound.
func (ot *ObjectType) ReleaseThis() {
	if ot.This == nil {
		return
	}
	for name, t := range ot.This.Unbound {
		ot.Props()[name] = t
	}
	ot.UnbindSignatures()
	ot.This = nil
}

// MakeTemplate turns the interface ot into one that holds its members
// unbound: a generic declaration takes it over as its body.
func (ot *ObjectType) MakeTemplate() {
	if this := ot.This; this != nil && this.Unbound != nil {
		ot.ReleaseThis()
		ot.This = &ThisMembers{Names: this.Names}
	}
}

// UnbindSignatures puts the unbound forms of ot's signatures back, for a
// further declaration to add to them.
func (ot *ObjectType) UnbindSignatures() {
	if ot.This == nil || ot.This.Unbound == nil {
		return
	}
	ot.CallSignatures = unboundSignatures(ot.CallSigs(), ot.This.Signatures)
	ot.ConstructSignatures = unboundSignatures(ot.ConstructSigs(), ot.This.Signatures)
	ot.IndexSignatures = unboundSignatures(ot.IndexSigs(), ot.This.Index)
}

func unboundSignatures[S comparable](sigs []S, unbound map[S]S) []S {
	var out []S
	for i, sig := range sigs {
		u, ok := unbound[sig]
		if ok && out == nil {
			out = append(make([]S, 0, len(sigs)), sigs[:i]...)
		}
		if out != nil {
			if !ok {
				u = sig
			}
			out = append(out, u)
		}
	}
	if out == nil {
		return sigs
	}
	return out
}

// UnboundView is the interface ot with its members' `this` unbound, for
// another receiver to bind: ot itself when it holds them so, or has none.
func (ot *ObjectType) UnboundView() *ObjectType {
	if ot.This == nil || ot.This.Unbound == nil {
		return ot
	}
	view := NewObjectType()
	view.PropertyDocs, view.Doc = ot.PropertyDocs, ot.Doc
	ot.CopyDisplay(view, func(a Type) Type { return a })
	for _, name := range ot.PropertyNames() {
		view.SetProperty(name, ot.UnboundProperty(name))
	}
	view.OptionalProperties = ot.OptionalProps()
	view.ReadOnlyProperties = ot.ReadOnlyProps()
	view.StringKeys = ot.StringKeyNames()
	view.WriteTypes = ot.PropWriteTypes()
	view.BaseTypes = ot.Bases()
	view.CallSignatures = unboundSignatures(ot.CallSigs(), ot.This.Signatures)
	view.ConstructSignatures = unboundSignatures(ot.ConstructSigs(), ot.This.Signatures)
	view.IndexSignatures = unboundSignatures(ot.IndexSigs(), ot.This.Index)
	view.This = &ThisMembers{Names: ot.This.Names}
	return view
}

// BindThis replaces `this` in t by receiver, structurally: type operators over
// it are left for the checker to evaluate.
func BindThis(t, receiver Type) Type {
	return substituteType(t, map[*TypeParameter]Type{PolymorphicThis: receiver})
}

// ThisParameter is `this` as written in the declaration of the interface of.
func ThisParameter(of *ObjectType) *TypeParameterType {
	return &TypeParameterType{Parameter: PolymorphicThis, ThisOf: of}
}

// IsPolymorphicThis reports whether t is an unbound `this`.
func IsPolymorphicThis(t Type) bool {
	tp, ok := t.(*TypeParameterType)
	return ok && tp.Parameter == PolymorphicThis
}

// substituteInterfaceBody instantiates the body of a generic interface that
// mentions `this`: the instance's members have it bound to the instance.
func (i *InstantiatedType) substituteInterfaceBody(body *ObjectType, substitutions map[*TypeParameter]Type) *ObjectType {
	memo := make(map[*ObjectType]*ObjectType)
	inst := NewObjectType()
	inst.This = &ThisMembers{Names: body.This.Names, Instance: i}
	inst.PropertyDocs, inst.Doc = body.PropertyDocs, body.Doc
	memo[body] = inst
	substitutions[PolymorphicThis] = inst
	body.CopyDisplay(inst, func(a Type) Type { return substituteTypeMemo(a, substitutions, memo) })
	substituteMembersMemo(body, inst, substitutions, memo)
	return inst
}
