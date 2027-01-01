package checker

import (
	"maps"
	"strconv"

	"github.com/nooga/paserati/pkg/types"
	"github.com/nooga/paserati/pkg/vm"
)

// Inference to a homomorphic mapped type `{ [K in keyof T]: Template }` over
// a type parameter T infers T itself from the argument, as tsc's reverse
// mapped types do: each member of the argument is read back through the
// template (Box<T[K]> against Box<number> gives number for that member).

// mappedOverParameter is the T of a `{ [K in keyof T]: ... }` that keeps the
// keys of T, or nil.
func mappedOverParameter(t types.Type) *types.TypeParameter {
	mapped, ok := t.(*types.MappedType)
	if !ok || mapped.NameType != nil {
		return nil
	}
	keyof, ok := mapped.ConstraintType.(*types.KeyofType)
	if !ok {
		return nil
	}
	if tp, ok := keyof.OperandType.(*types.TypeParameterType); ok {
		return tp.Parameter
	}
	return nil
}

// reverseMappedConstraint infers T from argType when pType maps over keyof T.
func (c *Checker) reverseMappedConstraint(pType *types.MappedType, argType types.Type) (TypeParameterConstraint, bool) {
	if inter, ok := pType.ConstraintType.(*types.IntersectionType); ok {
		// `[K in keyof T & keyof Options]` infers through its keyof T.
		var ofParam *types.KeyofType
		for _, m := range inter.Types {
			if keyof, ok := m.(*types.KeyofType); ok {
				if _, ok := keyof.OperandType.(*types.TypeParameterType); ok && ofParam == nil {
					ofParam = keyof
				}
			}
		}
		if ofParam == nil {
			return TypeParameterConstraint{}, false
		}
		clone := *pType
		clone.ConstraintType = ofParam
		pType = &clone
	}
	keyof, ok := pType.ConstraintType.(*types.KeyofType)
	if !ok || pType.NameType != nil {
		return TypeParameterConstraint{}, false
	}
	tp, ok := keyof.OperandType.(*types.TypeParameterType)
	if inter, isInter := keyof.OperandType.(*types.IntersectionType); isInter {
		// `{ [K in keyof (A & T)]: (A & T)[K] }` (Readonly<A & T>): tsc's
		// keyof of an intersection is keyof A | keyof T, and the keyof T
		// member infers T from the argument. Read it as the mapping over T.
		var param *types.TypeParameterType
		for _, m := range inter.Types {
			if mt, ok := m.(*types.TypeParameterType); ok && mt.Parameter != nil {
				if param != nil {
					return TypeParameterConstraint{}, false
				}
				param = mt
			}
		}
		ia, isIA := pType.ValueType.(*types.IndexedAccessType)
		if param == nil || !isIA || ia.ObjectType != keyof.OperandType {
			return TypeParameterConstraint{}, false
		}
		clone := *pType
		clone.ConstraintType = &types.KeyofType{OperandType: param}
		clone.ValueType = &types.IndexedAccessType{ObjectType: param, IndexType: ia.IndexType}
		pType, tp, ok = &clone, param, true
	}
	if !ok || tp.Parameter == nil {
		return TypeParameterConstraint{}, false
	}
	reversed := c.reverseMappedType(pType, tp.Parameter, argType)
	if reversed == nil {
		return TypeParameterConstraint{}, false
	}
	return TypeParameterConstraint{TypeParameter: tp.Parameter, InferredType: reversed, Confidence: confidenceHomomorphic}, true
}

// reverseMappedType is the T whose mapping through pType gives source, or
// nil when source is not an object, array or tuple.
func (c *Checker) reverseMappedType(pType *types.MappedType, t *types.TypeParameter, source types.Type) types.Type {
	switch src := source.(type) {
	case *types.ArrayType:
		return &types.ArrayType{ElementType: c.reverseMappedMember(pType, t, src.ElementType)}
	case *types.TupleType:
		elems := make([]types.Type, len(src.ElementTypes))
		for i, e := range src.ElementTypes {
			elems[i] = c.reverseMappedMember(pType, t, e)
		}
		var rest types.Type
		if arr, ok := src.RestElementType.(*types.ArrayType); ok {
			rest = &types.ArrayType{ElementType: c.reverseMappedMember(pType, t, arr.ElementType)}
		}
		return &types.TupleType{ElementTypes: elems, OptionalElements: src.OptionalElements, RestElementType: rest}
	}
	obj, ok := c.structuralObject(source)
	if !ok || obj == nil || len(obj.CallSigs()) > 0 || len(obj.ConstructSigs()) > 0 {
		return nil
	}
	result := types.NewObjectType()
	for _, name := range obj.PropertyNames() {
		propType := obj.Props()[name]
		member := c.reverseMappedMember(pType, t, propType)
		optional := obj.OptionalProps()[name] && pType.OptionalModifier != "+"
		switch {
		case optional:
			result.WithOptionalProperty(name, member)
		case obj.IsReadOnly(name):
			result.WithReadOnlyProperty(name, member)
		default:
			result.WithProperty(name, member)
		}
	}
	return result
}

// reverseMappedMember infers T[K] for one member: the template with T[K]
// replaced by a fresh type parameter, inferred against the member's type.
func (c *Checker) reverseMappedMember(pType *types.MappedType, t *types.TypeParameter, member types.Type) types.Type {
	if c.isMappedIndexedAccess(pType.ValueType, pType, t) {
		return member
	}
	placeholder := &types.TypeParameter{Name: "__reverse_" + t.Name}
	template := c.replaceMappedIndexedAccess(pType.ValueType, pType, t, &types.TypeParameterType{Parameter: placeholder}, map[types.Type]types.Type{})
	var found []types.Type
	// The placeholder is not a parameter of the signature being inferred.
	defer func(sig *types.Signature) { c.inferSig = sig }(c.inferSig)
	c.inferSig = &types.Signature{TypeParameters: []*types.TypeParameter{placeholder}}
	defer delete(c.inferMentions, c.inferSig)
	for _, con := range c.collectConstraintsFromTypeSeen(template, member, map[constraintTypePair]bool{}) {
		if con.TypeParameter == placeholder && con.InferredType != nil {
			found = append(found, con.InferredType)
		}
	}
	if len(found) > 0 && found[0] == types.Any && !c.holdsAny(member) {
		// An unannotated parameter tells nothing (`contains(k) {}`).
		found = nil
	}
	switch len(found) {
	case 0:
		return types.Unknown
	case 1:
		return found[0]
	}
	return types.NewUnionType(found...)
}

// holdsAny reports whether t is any or an object with a member that is.
func (c *Checker) holdsAny(t types.Type) bool {
	if obj, ok := t.(*types.ObjectType); ok {
		for _, p := range obj.Props() {
			if p == types.Any {
				return true
			}
		}
	}
	return t == types.Any
}

// isMappedIndexedAccess reports whether x is T[K] for the mapped type's K.
func (c *Checker) isMappedIndexedAccess(x types.Type, pType *types.MappedType, t *types.TypeParameter) bool {
	ia, ok := x.(*types.IndexedAccessType)
	if !ok {
		return false
	}
	switch obj := ia.ObjectType.(type) {
	case *types.TypeParameterType:
		if obj.Parameter == nil || (obj.Parameter != t && obj.Parameter.Name != t.Name) {
			return false
		}
	case *types.InferType:
		if obj.TypeParameter != t.Name {
			return false
		}
	default:
		return false
	}
	idx, ok := ia.IndexType.(*types.TypeParameterType)
	return ok && idx.Parameter != nil && idx.Parameter.Name == pType.TypeParameter
}

// replaceMappedIndexedAccess replaces T[K] in a template by with.
func (c *Checker) replaceMappedIndexedAccess(x types.Type, pType *types.MappedType, t *types.TypeParameter, with types.Type, memo map[types.Type]types.Type) types.Type {
	if x == nil {
		return nil
	}
	if c.isMappedIndexedAccess(x, pType, t) {
		return with
	}
	if done, ok := memo[x]; ok {
		return done
	}
	rec := func(y types.Type) types.Type { return c.replaceMappedIndexedAccess(y, pType, t, with, memo) }
	switch tt := x.(type) {
	case *types.ArrayType:
		return &types.ArrayType{ElementType: rec(tt.ElementType)}
	case *types.UnionType:
		members := make([]types.Type, len(tt.Types))
		for i, m := range tt.Types {
			members[i] = rec(m)
		}
		return types.NewUnionType(members...)
	case *types.TupleType:
		if tt.Variadic != nil {
			return tt.MapVariadic(rec, c.resolveSpread)
		}
		elems := make([]types.Type, len(tt.ElementTypes))
		for i, e := range tt.ElementTypes {
			elems[i] = rec(e)
		}
		var rest types.Type
		if tt.RestElementType != nil {
			rest = rec(tt.RestElementType)
		}
		return &types.TupleType{ElementTypes: elems, OptionalElements: tt.OptionalElements, RestElementType: rest}
	case *types.GenericTypeAliasForwardReference:
		args := make([]types.Type, len(tt.TypeArguments))
		for i, a := range tt.TypeArguments {
			args[i] = rec(a)
		}
		return &types.GenericTypeAliasForwardReference{AliasName: tt.AliasName, TypeArguments: args, Scope: tt.Scope}
	case *types.InstantiatedType:
		args := make([]types.Type, len(tt.TypeArguments))
		for i, a := range tt.TypeArguments {
			args[i] = rec(a)
		}
		return &types.InstantiatedType{Generic: tt.Generic, TypeArguments: args}
	case *types.KeyofType:
		return &types.KeyofType{OperandType: rec(tt.OperandType)}
	case *types.IndexedAccessType:
		return &types.IndexedAccessType{ObjectType: rec(tt.ObjectType), IndexType: rec(tt.IndexType)}
	case *types.MappedType:
		cp := *tt
		cp.ConstraintType, cp.ValueType, cp.NameType = rec(tt.ConstraintType), rec(tt.ValueType), rec(tt.NameType)
		return &cp
	case *types.ObjectType:
		cp := types.NewObjectType()
		memo[x] = cp
		cp.Instantiates = tt.Instantiates
		cp.GenericArgs = make([]types.Type, len(tt.GenericArgs))
		for i, a := range tt.GenericArgs {
			cp.GenericArgs[i] = rec(a)
		}
		for _, name := range tt.PropertyNames() {
			p := rec(tt.Props()[name])
			switch {
			case tt.OptionalProps()[name]:
				cp.WithOptionalProperty(name, p)
			case tt.IsReadOnly(name):
				cp.WithReadOnlyProperty(name, p)
			default:
				cp.WithProperty(name, p)
			}
		}
		for _, sig := range tt.CallSigs() {
			cp.WithCallSignature(c.replaceInSignature(sig, rec))
		}
		return cp
	}
	return x
}

func (c *Checker) replaceInSignature(sig *types.Signature, rec func(types.Type) types.Type) *types.Signature {
	cp := *sig
	cp.ParameterTypes = make([]types.Type, len(sig.ParameterTypes))
	for i, p := range sig.ParameterTypes {
		cp.ParameterTypes[i] = rec(p)
	}
	cp.ReturnType = rec(sig.ReturnType)
	if sig.RestParameterType != nil {
		cp.RestParameterType = rec(sig.RestParameterType)
	}
	return &cp
}

// mappedTemplate is the relation's MappedTemplate.
func (c *Checker) mappedTemplate(mt *types.MappedType) types.Type {
	value := mt.ValueType
	if mt.ConstraintType != nil {
		value = c.substituteTypes(value, map[string]types.Type{mt.TypeParameter: mt.ConstraintType})
	}
	if mt.OptionalModifier == "+" && c.rel.StrictNullChecks {
		return types.NewUnionType(value, types.Undefined)
	}
	return value
}

// apparentMappedType is tsc's getResolvedApparentTypeOfMappedType: a
// homomorphic mapped type over T whose constraint is an array or tuple type
// is the mapping of that constraint, an array or tuple itself.
func (c *Checker) apparentMappedType(mt *types.MappedType) types.Type {
	keyof, ok := mt.ConstraintType.(*types.KeyofType)
	if !ok || mt.NameType != nil {
		return nil
	}
	tp, ok := keyof.OperandType.(*types.TypeParameterType)
	if !ok || tp.Parameter == nil || tp.Parameter.Constraint == nil {
		return nil
	}
	constraint := tp.Parameter.Constraint
	switch k := constraint.(type) {
	case *types.ArrayType, *types.TupleType:
	case *types.ReadonlyType:
		if !types.IsReadonlyArrayLike(k) {
			return nil
		}
	default:
		return nil
	}
	expanded := c.expandIfMappedType(c.substituteTypes(mt, map[string]types.Type{tp.Parameter.Name: constraint}))
	if _, still := expanded.(*types.MappedType); still {
		return nil
	}
	return expanded
}

// mapHomomorphicOverArray is tsc's instantiateMappedArrayType and
// instantiateMappedTupleType: `{ [K in keyof T]: X }` with T an array or tuple
// is an array or tuple of X for each element, with the mapped type's ? and
// readonly modifiers applied to it. nil when T is not substituted by one.
func (c *Checker) mapHomomorphicOverArray(mt *types.MappedType, substitution map[string]types.Type, visited map[types.Type]types.Type) types.Type {
	keyof, ok := mt.ConstraintType.(*types.KeyofType)
	if !ok {
		return nil
	}
	// `{ [K in keyof P]: X }` in the true branch of a conditional inferring P
	// is substituted once P is known.
	var tp *types.TypeParameter
	var replacedBy string
	switch operand := keyof.OperandType.(type) {
	case *types.TypeParameterType:
		if operand.Parameter == nil {
			return nil
		}
		tp, replacedBy = operand.Parameter, operand.Parameter.Name
	case *types.InferType:
		tp, replacedBy = &types.TypeParameter{Name: operand.TypeParameter}, inferKey(operand.TypeParameter)
	default:
		return nil
	}
	repl, ok := substitution[replacedBy]
	if !ok {
		return nil
	}
	readonly := false
	if ro, isRO := repl.(*types.ReadonlyType); isRO {
		readonly, repl = true, ro.InnerType
	}
	if repl == types.Any && tp.Constraint != nil && everyMemberIsArrayLike(tp.Constraint) {
		// any, for a parameter that takes only arrays, is any[].
		repl = &types.ArrayType{ElementType: types.Any}
	}
	switch repl.(type) {
	case *types.ArrayType, *types.TupleType:
	default:
		return nil
	}
	if mt.NameType != nil {
		// Under an `as` clause the members of the array are mapped, not its
		// elements (tsc's instantiateMappedType). `[K in keyof T as K]: T[K]`
		// has each of them as it is.
		name, isParam := mt.NameType.(*types.TypeParameterType)
		if isParam && name.Parameter != nil && name.Parameter.Name == mt.TypeParameter &&
			mt.OptionalModifier == "" && mt.ReadonlyModifier == "" && c.isMappedIndexedAccess(mt.ValueType, mt, tp) {
			return substitution[replacedBy]
		}
		return nil
	}
	keySub := make(map[string]types.Type, len(substitution)+1)
	for k, v := range substitution {
		keySub[k] = v
	}
	// K is "0", "1", ... for the elements of a tuple, number for the rest.
	// T[K] stands for the element until the substitution puts it there: the
	// element may mention a type parameter of the same name as T.
	const elementName = "T[K]"
	template := c.replaceMappedIndexedAccess(mt.ValueType, mt, tp,
		&types.TypeParameterType{Parameter: &types.TypeParameter{Name: elementName}}, map[types.Type]types.Type{})
	element := func(e, key types.Type) types.Type {
		keySub[mt.TypeParameter] = key
		keySub[elementName] = e
		return c.substituteTypesWithVisited(template, keySub, make(map[types.Type]types.Type))
	}
	var result types.Type
	switch src := repl.(type) {
	case *types.ArrayType:
		elem := element(src.ElementType, types.Number)
		if mt.OptionalModifier == "+" {
			elem = types.NewUnionType(elem, types.Undefined)
		}
		result = &types.ArrayType{ElementType: elem}
	case *types.TupleType:
		elems := make([]types.Type, len(src.ElementTypes))
		for i, e := range src.ElementTypes {
			elems[i] = element(e, &types.LiteralType{Value: vm.String(strconv.Itoa(i))})
		}
		optional := src.OptionalElements
		switch mt.OptionalModifier {
		case "+":
			optional = make([]bool, len(elems))
			for i := range optional {
				optional[i] = true
			}
		case "-":
			optional = nil
		}
		var rest types.Type
		if src.RestElementType != nil {
			rest = src.RestElementType
			if arr, ok := rest.(*types.ArrayType); ok {
				rest = &types.ArrayType{ElementType: element(arr.ElementType, types.Number)}
			}
		}
		result = &types.TupleType{ElementTypes: elems, OptionalElements: optional, RestElementType: rest}
	}
	switch mt.ReadonlyModifier {
	case "+":
		readonly = true
	case "-":
		readonly = false
	}
	if readonly {
		return &types.ReadonlyType{InnerType: result}
	}
	return result
}

// distributeHomomorphicMapped is tsc's instantiateMappedType over a union:
// `{ [K in keyof T]: X }` with T a union maps each member on its own
// (Partial<Socket | TLSSocket> is Partial<Socket> | Partial<TLSSocket>, not
// a mapping over their common keys); a primitive member maps to itself. nil
// when T is not substituted by a union.
func (c *Checker) distributeHomomorphicMapped(mt *types.MappedType, substitution map[string]types.Type) types.Type {
	keyof, ok := mt.ConstraintType.(*types.KeyofType)
	if !ok {
		return nil
	}
	tp, ok := keyof.OperandType.(*types.TypeParameterType)
	if !ok || tp.Parameter == nil {
		return nil
	}
	repl, ok := substitution[tp.Parameter.Name]
	if !ok {
		return nil
	}
	if ia, isIA := repl.(*types.IndexedAccessType); isIA {
		if computed := c.computeIndexedAccessType(ia.ObjectType, ia.IndexType); computed != nil {
			repl = computed
		}
	}
	repl = c.declaredAlias(repl)
	over := func(t types.Type) types.Type {
		sub := maps.Clone(substitution)
		sub[tp.Parameter.Name] = t
		return c.substituteTypes(mt, sub)
	}
	if ref, ok := repl.(*types.TypeAliasForwardReference); ok {
		if c.mappedOver == ref {
			return nil
		}
		saved := c.mappedOver
		c.mappedOver = ref
		t := over(ref)
		c.mappedOver = saved
		if mapped, ok := t.(*types.MappedType); ok {
			mapped.Distribute = func() types.Type {
				if resolved := c.declaredAlias(ref); resolved != ref {
					if !isMappable(resolved) {
						return resolved
					}
					return over(resolved)
				}
				return nil
			}
		}
		return t
	}
	u, ok := repl.(*types.UnionType)
	if !ok {
		return nil
	}
	members := make([]types.Type, len(u.Types))
	for i, m := range u.Types {
		if members[i] = c.declaredAlias(m); isMappable(members[i]) {
			members[i] = over(members[i])
		}
	}
	return types.NewUnionType(members...)
}

// isMappable reports whether a homomorphic mapped type maps t, a member of a
// union, rather than being t itself as for a primitive.
func isMappable(t types.Type) bool {
	switch types.GetEffectiveType(t).(type) {
	case *types.ObjectType, *types.IntersectionType, *types.InstantiatedType, *types.ArrayType, *types.TupleType, *types.ReadonlyType, *types.MappedType, *types.TypeParameterType, *types.UnionType,
		*types.TypeAliasForwardReference, *types.ForwardReferenceType, *types.ParameterizedForwardReferenceType:
		return true
	}
	return t == types.Any || t == types.Unknown
}

// declaredAlias is the type that a reference to an alias written before its
// declaration (`type U = A | B; type A = ...`) stands for, or the reference
// while the alias is not resolved.
func (c *Checker) declaredAlias(t types.Type) types.Type {
	switch ref := t.(type) {
	case *types.TypeAliasForwardReference:
		if ref.Resolve != nil {
			if r := ref.Resolve(); r != nil {
				return r
			}
		}
	case *types.GenericTypeAliasForwardReference:
		if r := c.instantiateAliasReference(ref); r != nil {
			return r
		}
	}
	return t
}

// everyMemberIsArrayLike reports whether t is an array or tuple type, readonly
// or not, or a union of them.
func everyMemberIsArrayLike(t types.Type) bool {
	switch tt := t.(type) {
	case *types.ArrayType, *types.TupleType:
		return true
	case *types.ReadonlyType:
		return everyMemberIsArrayLike(tt.InnerType)
	case *types.UnionType:
		for _, m := range tt.Types {
			if !everyMemberIsArrayLike(m) {
				return false
			}
		}
		return len(tt.Types) > 0
	}
	return false
}
