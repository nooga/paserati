package types

// Relation is one checker's view of the type relations (assignability,
// comparability, widening, apparent members): the compiler options they
// depend on, the hooks into that checker's built-ins, and the state that
// bounds their recursion. Every checker has its own, so independent checkers
// can run on separate goroutines (#606) with their own options. A Relation is
// used by one goroutine at a time.
type Relation struct {
	// StrictNullChecks mirrors --strictNullChecks. When false null and
	// undefined are assignable to every type and widen to any, as in
	// TypeScript without the flag.
	StrictNullChecks bool

	// StrictFunctionTypes mirrors --strictFunctionTypes: when set, parameters
	// of signatures declared as function types (not methods) are compared
	// contravariantly instead of bivariantly.
	StrictFunctionTypes bool

	// PrimitivePrototypeMembers supplies the members of a primitive's wrapper
	// prototype ("string", "number", "boolean", "bigint", "array"), the array
	// one's for element when that is not nil.
	PrimitivePrototypeMembers func(kind string, element Type) map[string]Type

	// PrototypeMethods resolves a method on a primitive's prototype
	// ("string", "number", "array", "object", ...).
	PrototypeMethods GetMethodType

	// ExpandMapped expands a mapped type over concrete keys (Partial<Base>)
	// to the object type it maps to, or returns it as it is. The checker
	// supplies it; a mapped type nested in a member (`{ e: Partial<Base> }`)
	// reaches the relation unexpanded.
	ExpandMapped func(Type) Type

	// ApparentMapped is tsc's getResolvedApparentTypeOfMappedType: a
	// homomorphic mapped type over a type parameter constrained to arrays or
	// tuples is related as its mapping of that constraint (or nil). The
	// checker supplies it.
	ApparentMapped func(*MappedType) Type

	// MappedTemplate is the template of a generic mapped type with its key
	// parameter bound to all its keys, and undefined when it makes members
	// optional (tsc's getTemplateTypeFromMappedType). The checker supplies it.
	MappedTemplate func(*MappedType) Type

	// IndexedConstraint is the base constraint of a generic indexed access
	// (TRouter["_def"]["errorShape"] through TRouter's constraint), or nil:
	// an indexed access no other rule relates is related through it.
	IndexedConstraint func(*IndexedAccessType) Type

	// OpenElement reports whether source is a T[K] of which nothing is
	// known, T being unconstrained, and target a type without type
	// parameters. (T[K] is still related to every generic target: what tsc
	// knows of two generic types is not all modelled.)
	OpenElement func(source *IndexedAccessType, target Type) bool

	// IndexedWriteConstraint is what every T[K] takes, whatever T and K turn
	// out to be; nil when nothing is known to be taken.
	IndexedWriteConstraint func(*IndexedAccessType) Type

	// ConstraintsDeferred reports whether IndexedConstraint answers nil for
	// now. The checker supplies it.
	ConstraintsDeferred func() bool

	// ConditionalConstraint is what a deferred conditional type is known to
	// be (tsc's default constraint of a conditional type: its branches'
	// constraints), or nil when nothing is known. The checker supplies it.
	ConditionalConstraint func(*ConditionalType) Type

	// KnownMembers is the object of the members a generic type has whatever
	// its type parameters turn out to be, or nil when that is not modelled.
	// The checker supplies it.
	KnownMembers func(Type) *ObjectType

	// Settle evaluates the conditional types and indexed accesses in t that a
	// substitution decided. The checker supplies it.
	Settle func(Type) Type

	// GenericComplete reports whether g's declaration has all its members. The
	// checker supplies it.
	GenericComplete func(g *GenericType) bool

	// ResolveClassRef resolves a reference a generic class makes to itself
	// or another class in its own body (List<List<T>>) to the instance type
	// it names. The checker supplies it.
	ResolveClassRef func(*ParameterizedForwardReferenceType) Type

	// ResolveTypeof resolves a `typeof x` query written before x was typed
	// (a hoisted function's annotation), or returns it unchanged. The
	// checker supplies it.
	ResolveTypeof func(*TypeofType) Type

	// ResolveAliasRef instantiates a reference to a generic type alias
	// (Foo<T> in its own body), or returns nil. The checker supplies it.
	ResolveAliasRef func(*GenericTypeAliasForwardReference) Type

	// KeepWidening reports whether widening leaves a type parameter as it is,
	// as it does in tsc, rather than taking its constraint: those declared
	// around the code being checked. The checker supplies it.
	KeepWidening func(*TypeParameter) bool

	// SubstituteNames is t with the type parameters by names replaced. The
	// checker supplies it.
	SubstituteNames func(t Type, by map[string]Type) Type

	// WithThis is t with the `this` of its member name bound to receiver
	// rather than to t (tsc's getTypeWithThisArgument), or t itself when
	// that member mentions none. The checker supplies it.
	WithThis func(t, receiver Type, name string) Type

	instances instances
	variances variances

	// query is the state of the IsAssignable query being answered, and nested
	// how many others wait for it.
	query
	nested int
}

// query is the state of one IsAssignable query. Evaluating a conditional type
// while relating two others asks a query of its own: what is assumed about
// those two must not decide its branch.
type query struct {
	// weakExempt is the intersection-target member currently being related,
	// which is exempt from the weak-type check.
	weakExempt Type

	// expandingAliases counts, per alias name, the references being
	// expanded to relate two different recursive aliases.
	expandingAliases map[string]int

	// maybe holds, like tsc's maybeKeys, the (source, target) pairs
	// isAssignable is relating or has related within the current top-level
	// query, with their index in maybeStack. A pair in it relates by
	// assumption: a recursive type relates to itself, and a pair met again
	// is not related again. A pair that fails drops everything pushed after
	// it, since that may have assumed it; the query's end clears it all.
	maybe      map[assignPair]int
	maybeStack []assignPair

	// failed holds the pairs found unrelated during the outermost
	// IsAssignable query: assumptions only ever relate more, so a failure is
	// final wherever the pair is met again.
	failed map[failedPair]bool

	depth int

	// relatingInstances counts, per generic, the instantiations of it that
	// objectAssignable is relating (source and target sides together).
	relatingInstances map[*GenericType]int

	// relatingMethods counts, per generic method (by its first type
	// parameter), the pairs of its instantiations being related.
	relatingMethods map[*TypeParameter]int

	// expandingInstances counts, per generic, the lazily instantiated
	// references to it (InstantiatedType) isAssignable is expanding.
	expandingInstances map[*GenericType]int

	// counterparts pairs the type parameters of the two generic signatures
	// being related as written, both ways round (see pairTypeParameters).
	counterparts map[*TypeParameter]*TypeParameter
}

// maxNestedQueries bounds the queries answered while others wait: past it a
// query shares the assumptions of the one it interrupts, which ends it.
const maxNestedQueries = 8
