package types

// Incomplete reports whether members of ot are still to come: its declaration
// has not been reached, or it, or the generic it instantiates, waits for a
// base (AwaitsBases). What is computed from the set of its members (keyof, a
// mapped type, a conditional type's branch) has to wait until they are in.
func (ot *ObjectType) Incomplete() bool {
	return ot.Pending || ot.AwaitsBases || ot.Instantiates.AwaitsBases()
}

// AwaitsBases reports whether g is an interface waiting for a base (see
// ObjectType.AwaitsBases).
func (g *GenericType) AwaitsBases() bool {
	if g == nil {
		return false
	}
	body, ok := g.Body.(*ObjectType)
	return ok && body.AwaitsBases
}

// FilledInPlace reports whether ot's own members are still to come, and are
// added to ot itself: a copy made now would stay without them.
func (ot *ObjectType) FilledInPlace() bool {
	return ot.Pending || ot.AwaitsBases && ot.GenericName == ""
}
