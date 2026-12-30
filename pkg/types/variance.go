package types

import "slices"

// Two instances of one generic are related by their type arguments where the
// generic is known to vary with them, as in tsc: `Box<Dog>` is a `Box<Animal>`
// without comparing their members, which for generics that lead to ever larger
// instances of each other would not end.

// variance is how the instances of a generic vary with one type parameter.
type variance uint8

const (
	invariant     variance = 0
	covariant     variance = 1
	contravariant variance = 2
	bivariant     variance = covariant | contravariant
	// independent: the parameter is not witnessed in the generic at all.
	independent variance = 4
	// unmeasurable: how the instances relate does not follow from how the
	// arguments do (a mapped type over the parameter); only identical
	// arguments tell.
	unmeasurable variance = 8
)

// The markers stand for the arguments a parameter's variance is measured with:
// sub is assignable to super, other to neither.
type varianceMarkers struct {
	super, sub, other *TypeParameterType
	params            map[*TypeParameter]Type
}

func newVarianceMarkers() *varianceMarkers {
	super := &TypeParameterType{Parameter: &TypeParameter{Name: "(super)", Canonical: true}}
	m := &varianceMarkers{
		super: super,
		sub:   &TypeParameterType{Parameter: &TypeParameter{Name: "(sub)", Canonical: true, Constraint: super}},
		other: &TypeParameterType{Parameter: &TypeParameter{Name: "(other)", Canonical: true}},
	}
	m.params = map[*TypeParameter]Type{m.super.Parameter: nil, m.sub.Parameter: nil, m.other.Parameter: nil}
	return m
}

// variances measures the generics whose instances the relation meets.
type variances struct {
	markers *varianceMarkers
	of      map[*GenericType][]variance
	// measuring holds the generics being measured.
	measuring map[*GenericType]bool
	// markerInstances are the instances being compared to measure one: they
	// relate by their members.
	markerInstances map[Type]bool
	// unmeasured is set when what is being related tells nothing about the
	// parameter being measured.
	unmeasured bool
}

// relatedByVariance reports whether the instances of g with the arguments
// source and target relate because their arguments do. false means only that
// the arguments do not tell (decided is false then).
func (r *Relation) relatedByVariance(g *GenericType, source, target []Type) (related, decided bool) {
	if len(source) == 0 || len(source) != len(target) || len(source) != len(g.TypeParameters) {
		return false, false
	}
	if slices.EqualFunc(source, target, sameArgument) {
		return true, true
	}
	if r.variances.measuring[g] {
		return true, true // tsc's Ternary.Unknown: what is being found out
	}
	vs := r.variancesOf(g)
	if vs == nil {
		return false, false
	}
	for i, v := range vs {
		if !r.argumentRelated(v, source[i], target[i]) {
			// Measured variances are not trusted to tell instances apart,
			// as tsc does where nothing is unmeasurable: the members then
			// decide. Written ones are.
			p := g.TypeParameters[i]
			return false, p.In || p.Out
		}
	}
	return true, true
}

// sameArgument reports whether two type arguments are the same type.
func sameArgument(a, b Type) bool {
	return a == b || a != nil && b != nil && a.Equals(b)
}

func (r *Relation) argumentRelated(v variance, source, target Type) bool {
	switch {
	case v == independent || source == target:
		return true
	case v&unmeasurable != 0:
		return source.Equals(target)
	case v == covariant:
		return r.isAssignable(source, target)
	case v == contravariant:
		return r.isAssignable(target, source)
	case v == bivariant:
		return r.isAssignable(target, source) || r.isAssignable(source, target)
	}
	return r.isAssignable(source, target) && r.isAssignable(target, source)
}

// variancesOf is how g varies with each of its type parameters, or nil while
// its declaration is incomplete (tsc's getVariances).
func (r *Relation) variancesOf(g *GenericType) []variance {
	if vs, ok := r.variances.of[g]; ok {
		return vs
	}
	if r.GenericComplete == nil || !r.GenericComplete(g) {
		return nil
	}
	if r.variances.of == nil {
		r.variances.markers = newVarianceMarkers()
		r.variances.of = map[*GenericType][]variance{}
		r.variances.measuring = map[*GenericType]bool{}
		r.variances.markerInstances = map[Type]bool{}
	}
	r.variances.measuring[g] = true
	outer, unmeasured, nested := r.query, r.variances.unmeasured, r.nested
	r.nested = 0
	vs := make([]variance, len(g.TypeParameters))
	for i := range vs {
		r.variances.unmeasured = false
		vs[i] = r.measure(g, i)
		if r.variances.unmeasured {
			vs[i] |= unmeasurable
		}
	}
	r.query, r.variances.unmeasured, r.nested = outer, unmeasured, nested
	delete(r.variances.measuring, g)
	r.variances.of[g] = vs
	return vs
}

func (r *Relation) measure(g *GenericType, i int) variance {
	if p := g.TypeParameters[i]; p.In || p.Out {
		var v variance
		if p.Out {
			v |= covariant
		}
		if p.In {
			v |= contravariant
		}
		if v == bivariant {
			return invariant // `in out`
		}
		return v
	}
	m := r.variances.markers
	super, sub := r.markerInstance(g, i, m.super), r.markerInstance(g, i, m.sub)
	related := func(source, target Type) bool {
		r.query = query{}
		return r.isAssignable(source, target)
	}
	v := invariant
	if related(sub, super) {
		v |= covariant
	}
	if related(super, sub) {
		v |= contravariant
	}
	if v == bivariant && related(r.markerInstance(g, i, m.other), super) {
		return independent
	}
	return v
}

// markerInstance is g instantiated with its own parameters, except marker for
// the i-th.
func (r *Relation) markerInstance(g *GenericType, i int, marker Type) Type {
	args := make([]Type, len(g.TypeParameters))
	for j, p := range g.TypeParameters {
		args[j] = &TypeParameterType{Parameter: p}
	}
	args[i] = marker
	inst := NewInstantiatedType(g, args).Substitute()
	r.variances.markerInstances[inst] = true
	return inst
}

// noteUnmeasurable records that a type operator over the parameter being
// measured is being related.
func (r *Relation) noteUnmeasurable(ts ...Type) {
	if len(r.variances.measuring) == 0 || r.variances.unmeasured {
		return
	}
	for _, t := range ts {
		if MentionsAnyTypeParameter(t, r.variances.markers.params) {
			r.variances.unmeasured = true
			return
		}
	}
}

// trueBranch is what a deferred conditional type is where its check holds: a
// type parameter it checks is also what it was checked against (tsc's
// substitution types).
func trueBranch(ct *ConditionalType) Type {
	tp, ok := ct.CheckType.(*TypeParameterType)
	if !ok || tp.Parameter == nil || !MentionsTypeParameter(ct.TrueType, tp.Parameter) || MentionsInfer(ct.ExtendsType) {
		return ct.TrueType
	}
	return substituteType(ct.TrueType, map[*TypeParameter]Type{
		tp.Parameter: &IntersectionType{Types: []Type{tp, ct.ExtendsType}},
	})
}

// MentionsInfer reports whether t is or directly holds an `infer` placeholder.
func MentionsInfer(t Type) bool {
	var members []Type
	switch tt := t.(type) {
	case *InferType:
		return true
	case *UnionType:
		members = tt.Types
	case *IntersectionType:
		members = tt.Types
	}
	return slices.ContainsFunc(members, MentionsInfer)
}
