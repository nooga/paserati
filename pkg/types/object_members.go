package types

// Reads of an ObjectType's members go through these accessors, so that a
// type can fill its members in when they are first read: substitution makes
// instantiations whose members are substituted only if something reads them.

// SetLazyMembers makes fill fill in ot's members when one is first read or
// written: source's members with substitution applied. fill runs once.
func (ot *ObjectType) SetLazyMembers(source *ObjectType, substitution map[string]Type, fill func(*ObjectType)) {
	ot.lazy, ot.lazySource, ot.lazySubstitution = fill, source, substitution
}

// LazySource reports, for an object whose members are not filled in yet,
// the object and substitution they will be made from. A walk asking what
// the members could mention asks these instead of filling them in, which
// would substitute (and so walk) further.
func (ot *ObjectType) LazySource() (*ObjectType, map[string]Type, bool) {
	if ot.lazy == nil {
		return nil, nil, false
	}
	return ot.lazySource, ot.lazySubstitution, true
}

// Materialize fills in members not filled in yet. Accessors call it; a plain
// write to a member field calls it first.
func (ot *ObjectType) Materialize() {
	if fill := ot.lazy; fill != nil {
		ot.lazy, ot.lazySource, ot.lazySubstitution = nil, nil, nil
		fill(ot)
	}
}

// ResetMembers empties ot's members (and drops any not filled in yet), for
// filling them in again.
func (ot *ObjectType) ResetMembers() {
	ot.lazy, ot.lazySource, ot.lazySubstitution = nil, nil, nil
	ot.Properties, ot.OptionalProperties, ot.ReadOnlyProperties = nil, nil, nil
	ot.PropertyOrder, ot.WriteTypes, ot.StringKeys = nil, nil, nil
	ot.CallSignatures, ot.ConstructSignatures, ot.IndexSignatures = nil, nil, nil
	ot.BaseTypes = nil
}

// Props returns the own properties by name.
func (ot *ObjectType) Props() map[string]Type {
	if ot.lazy != nil {
		ot.Materialize()
	}
	return ot.Properties
}

// OptionalProps returns which own properties are optional.
func (ot *ObjectType) OptionalProps() map[string]bool {
	if ot.lazy != nil {
		ot.Materialize()
	}
	return ot.OptionalProperties
}

// ReadOnlyProps returns which own properties are readonly.
func (ot *ObjectType) ReadOnlyProps() map[string]bool {
	if ot.lazy != nil {
		ot.Materialize()
	}
	return ot.ReadOnlyProperties
}

// PropWriteTypes returns the own properties' WriteTypes.
func (ot *ObjectType) PropWriteTypes() map[string]Type {
	if ot.lazy != nil {
		ot.Materialize()
	}
	return ot.WriteTypes
}

// SetWriteType records what the own property name's setter takes.
func (ot *ObjectType) SetWriteType(name string, t Type) {
	ot.Materialize()
	if ot.WriteTypes == nil {
		ot.WriteTypes = map[string]Type{}
	}
	ot.WriteTypes[name] = t
}

// CopyWriteTypes gives to ot's write types, each put through rewrite.
func (ot *ObjectType) CopyWriteTypes(to *ObjectType, rewrite func(Type) Type) {
	for name, t := range ot.PropWriteTypes() {
		to.SetWriteType(name, rewrite(t))
	}
}

// PropOrder returns the order own properties were first added in.
func (ot *ObjectType) PropOrder() []string {
	if ot.lazy != nil {
		ot.Materialize()
	}
	return ot.PropertyOrder
}

// CallSigs returns the call signatures.
func (ot *ObjectType) CallSigs() []*Signature {
	if ot.lazy != nil {
		ot.Materialize()
	}
	return ot.CallSignatures
}

// ConstructSigs returns the construct signatures.
func (ot *ObjectType) ConstructSigs() []*Signature {
	if ot.lazy != nil {
		ot.Materialize()
	}
	return ot.ConstructSignatures
}

// IndexSigs returns the index signatures.
func (ot *ObjectType) IndexSigs() []*IndexSignature {
	if ot.lazy != nil {
		ot.Materialize()
	}
	return ot.IndexSignatures
}

// Bases returns the base types (heritage of a class or interface).
func (ot *ObjectType) Bases() []Type {
	if ot.lazy != nil {
		ot.Materialize()
	}
	return ot.BaseTypes
}
