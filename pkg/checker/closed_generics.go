package checker

import "github.com/nooga/paserati/pkg/types"

// An instantiation of a generic (Set<T>, ZodType<Output>) names in its
// members only the generic's own parameters, already replaced by its
// arguments, when the generic is closed: substituting into it can change
// only the arguments. One whose arguments do not change is kept as it is,
// and a copy with substituted arguments is still an instantiation of the
// generic (assignability relates two by their arguments).
//
// Closedness also decides what becomes of the instantiations made while the
// generic was still being declared (`use(): ProcedureBuilder<...>` inside
// ProcedureBuilder, or a module in an import cycle naming it before its
// declaration is done): completeGeneric refills a closed generic's from the
// final body, and substitution copies of them stay instantiations (and so
// get re-instantiated from the complete generic). An open generic's keep the
// members declared before them, and every copy inherits the gap. So the walk
// below must not call a generic open for what substitution replaces anyway:
// a lazily substituted member (`caller: CallerOverride<TContext>` copies the
// alias body, which names the alias's own TContext) binds the names its
// substitution replaces.

// instantiationUnchanged reports whether substitution leaves typ, an
// instantiation of a closed generic, as it is.
func (c *Checker) instantiationUnchanged(typ *types.ObjectType, substitution map[string]types.Type, visited map[types.Type]types.Type) bool {
	if !c.closedInstantiation(typ, substitution) {
		return false
	}
	for _, a := range typ.GenericArgs {
		if c.substituteTypesWithVisited(a, substitution, visited) != a {
			return false
		}
	}
	return true
}

// closedInstantiation reports whether typ instantiates a closed generic, and
// substitution does not bind the `this` a class's members hold unbound (see
// reinstantiate).
func (c *Checker) closedInstantiation(typ *types.ObjectType, substitution map[string]types.Type) bool {
	g := typ.Instantiates
	if g == nil || typ.Pending || len(typ.GenericArgs) != len(g.TypeParameters) {
		return false
	}
	if _, bindsThis := substitution["this"]; bindsThis && typ.IsClassInstance() {
		return false
	}
	return c.genericClosed(g)
}

// genericClosed reports whether g's body mentions no type parameter but its
// own and those its body declares (signature, mapped and infer parameters):
// a generic declared inside a generic function may name the function's.
func (c *Checker) genericClosed(g *types.GenericType) bool {
	if !c.instCache.complete[g] {
		return g.AwaitsBases() && c.instCache.outside[g]
	}
	if closed, ok := c.instCache.closed[g]; ok {
		return closed
	}
	w := closedWalk{
		// The polymorphic this is bound by whatever holds the member, and
		// closedInstantiation answers for a substitution rebinding it.
		params:  map[*types.TypeParameter]bool{types.PolymorphicThis: true},
		visited: map[types.Type]bool{},
	}
	for _, tp := range g.TypeParameters {
		w.params[tp] = true
	}
	closed := !w.foreign(g.Body, nil)
	c.instCache.closed[g] = closed
	return closed
}

type closedWalk struct {
	params  map[*types.TypeParameter]bool
	visited map[types.Type]bool
}

// foreign reports whether t may mention a type parameter not bound inside
// the generic. names are the mapped and infer parameters in scope, which
// are bound by name. Kinds it does not know count as foreign.
func (w *closedWalk) foreign(t types.Type, names []string) bool {
	switch tt := t.(type) {
	case nil, *types.Primitive, *types.LiteralType, *types.EnumType, *types.EnumMemberType, *types.ForwardReferenceType, *types.TypeAliasForwardReference, *types.TypeofType:
		return false
	case *types.TypeParameterType:
		if tt.Parameter == nil {
			return true
		}
		if w.params[tt.Parameter] {
			return false
		}
		for _, n := range names {
			if n == tt.Parameter.Name {
				return false
			}
		}
		return true
	case *types.ArrayType:
		return w.foreign(tt.ElementType, names)
	case *types.ReadonlyType:
		return w.foreign(tt.InnerType, names)
	case *types.UnionType:
		return w.any(tt.Types, names)
	case *types.IntersectionType:
		return w.any(tt.Types, names)
	case *types.TupleType:
		return w.any(tt.ElementTypes, names) || w.foreign(tt.RestElementType, names) || w.any(tt.Trailing, names) || w.any(tt.VariadicTypes(), names)
	case *types.KeyofType:
		return w.foreign(tt.OperandType, names)
	case *types.IndexedAccessType:
		return w.foreign(tt.ObjectType, names) || w.foreign(tt.IndexType, names)
	case *types.MappedType:
		inner := append(names[:len(names):len(names)], tt.TypeParameter)
		return w.foreign(tt.ConstraintType, names) || w.foreign(tt.ValueType, inner) || w.foreign(tt.NameType, inner)
	case *types.ConditionalType:
		inner := names[:len(names):len(names)]
		collectInferTypeNames(tt.ExtendsType, &inner, map[types.Type]bool{})
		return w.foreign(tt.CheckType, names) || w.foreign(tt.ExtendsType, inner) ||
			w.foreign(tt.TrueType, inner) || w.foreign(tt.FalseType, names)
	case *types.InferType:
		return false
	case *types.StringMappingType:
		return w.foreign(tt.Type, names)
	case *types.TypePredicateType:
		return w.foreign(tt.Type, names)
	case *types.TemplateLiteralType:
		for _, p := range tt.Parts {
			if w.foreign(p.Type, names) {
				return true
			}
		}
		return false
	case *types.InstantiatedType:
		return w.any(tt.TypeArguments, names)
	case *types.ParameterizedForwardReferenceType:
		return w.any(tt.TypeArguments, names)
	case *types.GenericTypeAliasForwardReference:
		return w.any(tt.TypeArguments, names)
	case *types.GenericType:
		return false
	case *types.ObjectType:
		if w.visited[t] {
			return false
		}
		w.visited[t] = true
		if tt.OnlyArgumentsMention() {
			return w.any(tt.GenericArgs, names)
		}
		if source, subst, lazy := tt.LazySource(); lazy {
			// Its members will be source's, substituted: reading them would
			// fill them in, and a generic naming itself with growing
			// arguments (`next(): Grow<Wrap<T>>`) has no last instantiation.
			// The source's names subst replaces (an alias's own parameters:
			// `caller: CallerOverride<TContext>` copies the alias body) are
			// bound by it.
			inner := names[:len(names):len(names)]
			for name, v := range subst {
				if w.foreign(v, names) {
					return true
				}
				inner = append(inner, name)
			}
			return w.foreign(source, inner)
		}
		for _, p := range tt.Props() {
			if w.foreign(p, names) {
				return true
			}
		}
		if w.any(tt.GenericArgs, names) || w.any(tt.Bases(), names) {
			return true
		}
		for _, sigs := range [][]*types.Signature{tt.CallSigs(), tt.ConstructSigs()} {
			for _, sig := range sigs {
				if sig == nil {
					continue
				}
				for _, tp := range sig.TypeParameters {
					w.params[tp] = true
				}
				for _, tp := range sig.TypeParameters {
					if w.foreign(tp.Constraint, names) || w.foreign(tp.Default, names) {
						return true
					}
				}
				if w.any(sig.ParameterTypes, names) || w.foreign(sig.ReturnType, names) ||
					w.foreign(sig.RestParameterType, names) || w.foreign(sig.ThisType, names) {
					return true
				}
			}
		}
		for _, sig := range tt.IndexSigs() {
			if sig == nil {
				continue
			}
			inner := names
			if sig.IsMapped && sig.TypeParameter != "" {
				inner = append(names[:len(names):len(names)], sig.TypeParameter)
			}
			if w.foreign(sig.KeyType, inner) || w.foreign(sig.ValueType, inner) || w.foreign(sig.ConstraintType, names) {
				return true
			}
		}
		return false
	}
	return true
}

func (w *closedWalk) any(ts []types.Type, names []string) bool {
	for _, t := range ts {
		if w.foreign(t, names) {
			return true
		}
	}
	return false
}

// collectInferTypeNames appends the names `infer X` declares in t.
func collectInferTypeNames(t types.Type, names *[]string, seen map[types.Type]bool) {
	forEachInferType(t, seen, func(it *types.InferType) { *names = append(*names, it.TypeParameter) })
}

// forEachInferType calls fn with each `infer X` in t.
func forEachInferType(t types.Type, seen map[types.Type]bool, fn func(*types.InferType)) {
	switch tt := t.(type) {
	case *types.InferType:
		if !tt.Outer {
			fn(tt)
		}
	case *types.ArrayType:
		forEachInferType(tt.ElementType, seen, fn)
	case *types.ReadonlyType:
		forEachInferType(tt.InnerType, seen, fn)
	case *types.UnionType:
		for _, m := range tt.Types {
			forEachInferType(m, seen, fn)
		}
	case *types.IntersectionType:
		for _, m := range tt.Types {
			forEachInferType(m, seen, fn)
		}
	case *types.TupleType:
		for _, m := range tt.ElementTypes {
			forEachInferType(m, seen, fn)
		}
		forEachInferType(tt.RestElementType, seen, fn)
		for _, m := range tt.VariadicTypes() {
			forEachInferType(m, seen, fn)
		}
		for _, m := range tt.Trailing {
			forEachInferType(m, seen, fn)
		}
	case *types.TemplateLiteralType:
		for _, p := range tt.Parts {
			forEachInferType(p.Type, seen, fn)
		}
	case *types.InstantiatedType:
		for _, a := range tt.TypeArguments {
			forEachInferType(a, seen, fn)
		}
	case *types.GenericTypeAliasForwardReference:
		for _, a := range tt.TypeArguments {
			forEachInferType(a, seen, fn)
		}
	case *types.ObjectType:
		if seen[t] {
			return
		}
		seen[t] = true
		if tt.OnlyArgumentsMention() {
			for _, a := range tt.GenericArgs {
				forEachInferType(a, seen, fn)
			}
			return
		}
		if source, subst, lazy := tt.LazySource(); lazy {
			for _, v := range subst {
				forEachInferType(v, seen, fn)
			}
			forEachInferType(source, seen, fn)
			return
		}
		for _, p := range tt.Props() {
			forEachInferType(p, seen, fn)
		}
		for _, a := range tt.GenericArgs {
			forEachInferType(a, seen, fn)
		}
		for _, sigs := range [][]*types.Signature{tt.CallSigs(), tt.ConstructSigs()} {
			for _, sig := range sigs {
				if sig == nil {
					continue
				}
				forEachInferType(sig.ThisType, seen, fn)
				for _, p := range sig.ParameterTypes {
					forEachInferType(p, seen, fn)
				}
				forEachInferType(sig.ReturnType, seen, fn)
				forEachInferType(sig.RestParameterType, seen, fn)
			}
		}
	}
}

// mentionsParameter reports whether t may mention a type parameter that
// nothing inside t binds. The polymorphic this does not count.
func mentionsParameter(t types.Type) bool {
	w := closedWalk{
		params:  map[*types.TypeParameter]bool{types.PolymorphicThis: true},
		visited: map[types.Type]bool{},
	}
	return w.foreign(t, nil)
}
