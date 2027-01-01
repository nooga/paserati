package types

import (
	"github.com/nooga/paserati/pkg/vm"
	"maps"
	"slices"
	"strconv"
	"strings"
)

// --- Type Assignability ---

// IsAssignable checks if a value of type `source` can be assigned to a variable
// of type `target`. This is moved from checker to types package for clean separation.
// simplifyMappedType converts a MappedType with a simple constraint (string/number/symbol)
// to an ObjectType with an index signature, so assignability checks work correctly.
func simplifyMappedType(t Type) Type {
	mt, ok := t.(*MappedType)
	if !ok {
		return t
	}
	if mt.ConstraintType == String || mt.ConstraintType == Number || mt.ConstraintType == Symbol {
		obj := NewObjectType()
		valueType := mt.ValueType
		if valueType == nil {
			valueType = Any
		}
		obj.Materialize()
		obj.IndexSignatures = append(obj.IndexSigs(), &IndexSignature{
			KeyType:   mt.ConstraintType,
			ValueType: valueType,
		})
		return obj
	}
	return t
}

func (r *Relation) IsAssignable(source, target Type) bool {
	if r.depth > 0 && r.nested < maxNestedQueries {
		outer := r.query
		r.query = query{}
		r.nested++
		defer func() {
			r.query = outer
			r.nested--
		}()
	}
	return r.isAssignable(source, target)
}

// IsAssignableForCallArgument checks assignability like IsAssignable, but
// additionally accepts a `void`-returning function argument wherever the
// parameter's declared type is itself a function type, regardless of the
// specific return type that function type declares. This matches
// TypeScript's special-casing of void-returning callbacks (see the TS
// handbook's discussion of `void`): a callback written without an explicit
// return (e.g. `(v, i) => { console.log(v, i); }`) is assignable to a
// callback parameter typed as returning `undefined` or any other type,
// because the return value is ignored by the caller (e.g.
// Array.prototype.forEach).
//
// This is intentionally narrower than IsAssignable: it only kicks in when
// both source and target are callable function types, and it is meant to be
// used specifically when checking values passed as call arguments — not for
// general variable/property assignability, where a mismatched return type
// should still be reported.
func (r *Relation) IsAssignableForCallArgument(source, target Type) bool {
	if r.isAssignable(source, target) {
		return true
	}

	// An optional callback parameter (e.g. `sort(comparefn?: (a, b) => number)`)
	// is represented as `T | undefined` at the call site. Unwrap the union and
	// try each member so the void-tolerant check still applies to the
	// function-typed member.
	if targetUnion, ok := target.(*UnionType); ok {
		for _, member := range targetUnion.Types {
			if r.IsAssignableForCallArgument(source, member) {
				return true
			}
		}
		return false
	}

	sourceObj, sourceOk := source.(*ObjectType)
	targetObj, targetOk := target.(*ObjectType)
	if !sourceOk || !targetOk || !sourceObj.IsCallable() || !targetObj.IsCallable() {
		return false
	}

	// Only the call-signature return type gets the void-tolerant treatment;
	// a target that also declares required properties must still have those
	// checked normally, so don't take the lenient path for it.
	if len(targetObj.Props()) > 0 {
		return false
	}

	sourceSigs := sourceObj.GetCallSignatures()
	targetSigs := targetObj.GetCallSignatures()
	if len(sourceSigs) == 0 || len(targetSigs) == 0 {
		return false
	}

	for _, targetSig := range targetSigs {
		for _, sourceSig := range sourceSigs {
			if r.isSignatureAssignableForCallbackArgument(sourceSig, targetSig) {
				return true
			}
		}
	}
	return false
}

// maxRelatedNesting is how deep one generic's instantiations may nest on
// each side before objectAssignable assumes they relate.
const maxRelatedNesting = 3

// assignPair keys Relation.maybe.
type assignPair struct{ source, target Type }

// failedPair keys Relation.failed; deferred tells whether indexed accesses were
// being related without their constraints.
type failedPair struct {
	assignPair
	deferred bool
}

// enterInstantiation records that isAssignable expands a reference to g. It
// reports false, recording nothing, once maxRelatedNesting references to g
// are being expanded; otherwise done undoes the record.
func (r *Relation) enterInstantiation(g *GenericType) (done func(), ok bool) {
	if r.expandingInstances[g] >= maxRelatedNesting {
		return nil, false
	}
	if r.expandingInstances == nil {
		r.expandingInstances = make(map[*GenericType]int)
	}
	r.expandingInstances[g]++
	return func() { r.expandingInstances[g]-- }, true
}

func (r *Relation) isAssignable(source, target Type) bool {
	if source == nil || target == nil {
		return false
	}
	source, target = Unwrap(source), Unwrap(target)
	if isLate(source) || isLate(target) {
		return true // not known yet, so nothing is known to be wrong
	}

	// Every Type is a pointer, so the pair itself is the key.
	pairKey := assignPair{r.instances.identity(source), r.instances.identity(target)}
	if pairKey.source == pairKey.target && source != target {
		return true // instances of one generic with the same arguments
	}
	failure := failedPair{assignPair: pairKey, deferred: r.ConstraintsDeferred != nil && r.ConstraintsDeferred()}
	if r.weakExempt == nil && r.failed[failure] {
		return false
	}
	weakExempt := r.weakExempt
	if _, ok := r.maybe[pairKey]; ok {
		return true
	}
	if r.maybe == nil {
		r.maybe = make(map[assignPair]int)
	}
	start := len(r.maybeStack)
	r.maybe[pairKey] = start
	r.maybeStack = append(r.maybeStack, pairKey)
	r.depth++
	related := false
	defer func() {
		r.depth--
		if r.depth == 0 {
			clear(r.maybe)
			r.maybeStack = r.maybeStack[:0]
			clear(r.failed)
		} else if !related {
			// What was assumed or concluded under this pair no longer holds.
			for _, k := range r.maybeStack[start:] {
				delete(r.maybe, k)
			}
			r.maybeStack = r.maybeStack[:start]
		}
	}()
	related = r.isAssignableStep(source, target)
	if !related && r.IndexedConstraint != nil {
		if ia, ok := source.(*IndexedAccessType); ok {
			base := r.IndexedConstraint(ia)
			if base == Any && r.OpenElement != nil && r.OpenElement(ia, target) {
				base = Unknown
			}
			if base != nil && base != source {
				related = r.isAssignable(base, target)
			}
		}
		// A target `T['k']` with a literal key takes what its constraint's
		// `['k']` takes (tsc relates to the write type of the base object).
		if ia, ok := target.(*IndexedAccessType); ok && !related && literalKeys(ia.IndexType) {
			if base := r.IndexedConstraint(ia); base != nil && base != target && base != Unknown {
				related = r.isAssignable(source, base)
			}
		}
		if ia, ok := target.(*IndexedAccessType); ok && !related {
			// S[K] is a T[K] when S is a T. (Whether a key fits `${K}` is not
			// known well enough to conclude from: see matchesTemplateHole.)
			if sa, ok := source.(*IndexedAccessType); ok {
				_, template := ia.IndexType.(*TemplateLiteralType)
				related = (sa.IndexType.Equals(ia.IndexType) || !template && r.isAssignable(sa.IndexType, ia.IndexType)) &&
					r.isAssignable(sa.ObjectType, ia.ObjectType)
			}
			if !related && r.IndexedWriteConstraint != nil {
				if base := r.IndexedWriteConstraint(ia); base != nil {
					if weakExempt == target {
						r.weakExempt = base
					}
					related = r.isAssignable(source, base)
					r.weakExempt = weakExempt
				}
			}
		}
	}
	if !related && weakExempt == nil {
		if r.failed == nil {
			r.failed = map[failedPair]bool{}
		}
		r.failed[failure] = true
	}
	return related
}

// settledIndex is the member an indexed access of a name with a literal key
// reads, or t itself when it is anything else.
func (r *Relation) settledIndex(t Type) Type {
	ia, ok := t.(*IndexedAccessType)
	if !ok || r.Settle == nil || !literalKeys(ia.IndexType) {
		return t
	}
	switch ia.ObjectType.(type) {
	case *TypeAliasForwardReference, *ParameterizedForwardReferenceType:
		return r.Settle(t)
	}
	return t
}

// isAssignableStep is isAssignable for a pair not already assumed.
func (r *Relation) isAssignableStep(source, target Type) bool {
	// A type that reads a member of itself (`next: List["head"]`) was written
	// before it had any.
	source, target = r.settledIndex(source), r.settledIndex(target)
	// The checker expands a mapped type first: over string it substitutes
	// the key into the template (`{ [K in string]: any[K] extends infer V ?
	// ... }`, tRPC's DecorateRouterRecord<any>), which simplifyMappedType,
	// for Record<string, T>, does not.
	if r.ExpandMapped != nil {
		if _, ok := source.(*MappedType); ok {
			source = r.ExpandMapped(source)
		}
		if _, ok := target.(*MappedType); ok {
			target = r.ExpandMapped(target)
		}
	}
	_, mappedSource := source.(*MappedType)
	_, mappedTarget := target.(*MappedType)
	if mappedSource || mappedTarget {
		r.noteUnmeasurable(source, target)
	}
	source = simplifyMappedType(source)
	target = simplifyMappedType(target)
	source = simplifyKeyof(source)
	target = simplifyKeyof(target)
	// S is assignable to keyof T if it is to keyof C, C the constraint of T:
	// whatever T is, it has at least the keys of C.
	if kt, ok := target.(*KeyofType); ok {
		if tp, ok := kt.OperandType.(*TypeParameterType); ok {
			var constraint Type
			if tp.ThisOf != nil {
				constraint = tp.ThisOf
			} else if tp.Parameter != nil {
				constraint = tp.Parameter.Constraint
			}
			if keys := simplifyKeyof(&KeyofType{OperandType: constraint}); constraint != nil {
				if _, deferred := keys.(*KeyofType); !deferred && r.isAssignable(source, keys) {
					return true
				}
			}
		}
	}
	// Any `keyof X` is a property key: it relates to whatever takes
	// string | number | symbol, its constraint (tsc's keyofConstraintType).
	if _, ok := source.(*KeyofType); ok {
		if _, isKeyof := target.(*KeyofType); !isKeyof && r.isAssignable(NewUnionType(String, Number, Symbol), target) {
			return true
		}
	}
	if r.ResolveTypeof != nil {
		if q, ok := source.(*TypeofType); ok {
			if resolved := r.ResolveTypeof(q); resolved != source {
				return r.IsAssignable(resolved, target)
			}
		}
		if q, ok := target.(*TypeofType); ok {
			if resolved := r.ResolveTypeof(q); resolved != target {
				return r.IsAssignable(source, resolved)
			}
		}
	}
	// `{}` has none of the members a `{ [K in keyof T]?: X }` may have.
	if tm, ok := target.(*MappedType); ok && tm.OptionalModifier == "+" {
		if obj, ok := source.(*ObjectType); ok && IsEmptyObjectType(obj) && !obj.IsClassInstance() {
			return true
		}
	}
	if related, decided := homomorphicMappedRelated(source, target); decided {
		return related
	}
	// Two generic mapped types with the same modifiers relate when the
	// target's keys are among the source's and the templates relate (tsc's
	// mappedTypeRelatedTo).
	// FIXME: templates naming their key parameter differently are not
	// unified; such pairs fall through to the rules below.
	if sm, ok := source.(*MappedType); ok {
		if tm, ok := target.(*MappedType); ok && sm.TypeParameter == tm.TypeParameter &&
			sm.OptionalModifier == tm.OptionalModifier && sm.ReadonlyModifier == tm.ReadonlyModifier &&
			sm.ConstraintType != nil && tm.ConstraintType != nil && sm.ValueType != nil && tm.ValueType != nil &&
			(tm.ConstraintType.Equals(sm.ConstraintType) || r.isAssignable(tm.ConstraintType, sm.ConstraintType)) &&
			(sm.NameType == nil) == (tm.NameType == nil) && (sm.NameType == nil || sm.NameType.Equals(tm.NameType)) &&
			r.isAssignable(sm.ValueType, tm.ValueType) {
			return true
		}
	}
	if related, decided := r.stringMappingRelated(source, target); decided {
		return related
	}
	if sm, ok := source.(*MappedType); ok && r.ApparentMapped != nil {
		if apparent := r.ApparentMapped(sm); apparent != nil {
			return r.IsAssignable(apparent, target)
		}
	}
	// A generic mapped type ({ [K in keyof T]: X }) has whatever keys T
	// has: against an object of string index signatures only, its template
	// must fit each (tsc's typeRelatedToIndexInfo of the template type).
	if sm, ok := source.(*MappedType); ok && sm.ValueType != nil {
		if to, ok := target.(*ObjectType); ok && len(to.Props()) == 0 && len(to.CallSigs()) == 0 && len(to.ConstructSigs()) == 0 && len(to.IndexSigs()) > 0 {
			template := sm.ValueType
			if r.MappedTemplate != nil {
				template = r.MappedTemplate(sm)
			}
			for _, sig := range to.IndexSigs() {
				if sig.KeyType != String || !r.IsAssignable(template, sig.ValueType) {
					return false
				}
			}
			return true
		}
	}

	// Handle forward references - they should be treated as equivalent to each other
	// This is a simple approach for now - in a full implementation, we'd resolve them properly
	if sourceRef, ok := source.(*TypeAliasForwardReference); ok {
		if targetRef, ok := target.(*TypeAliasForwardReference); ok {
			if sourceRef.AliasName == targetRef.AliasName {
				return true
			}
			// Two recursive aliases (`type A = [string, A]`, `type B =
			// [string, B]`) relate structurally; the pair is assumed
			// related while their bodies are compared.
			if sourceRef.Resolve != nil && targetRef.Resolve != nil {
				rs, rt := sourceRef.Resolve(), targetRef.Resolve()
				if rs != nil && rt != nil && rs != source && rt != target {
					if _, isRef := rs.(*TypeAliasForwardReference); !isRef {
						if _, isRef := rt.(*TypeAliasForwardReference); !isRef {
							return r.isAssignable(rs, rt)
						}
					}
				}
			}
			return false
		}
		// For now, we'll be permissive with forward references in one direction
		// In a full implementation, we'd resolve the forward reference first
		return true
	}
	if _, ok := target.(*TypeAliasForwardReference); ok {
		// Target is a forward reference - be permissive for now
		return true
	}

	// NoInfer<X> (a lib intrinsic Paserati keeps as a reference) relates as X.
	if x := noInferArg(source); x != nil {
		return r.isAssignable(x, target)
	}
	if x := noInferArg(target); x != nil {
		return r.isAssignable(source, x)
	}

	// Handle generic forward references
	if sourceGenRef, ok := source.(*GenericTypeAliasForwardReference); ok {
		if targetGenRef, ok := target.(*GenericTypeAliasForwardReference); ok {
			if sourceGenRef.AliasName == targetGenRef.AliasName {
				return true
			}
			return r.relateAliasRefs(sourceGenRef, targetGenRef)
		}
		if t := r.importedDeclaration(sourceGenRef); t != nil {
			return r.isAssignable(t, target)
		}
		// For now, be permissive with generic forward references
		return true
	}
	if targetGenRef, ok := target.(*GenericTypeAliasForwardReference); ok {
		if t := r.importedDeclaration(targetGenRef); t != nil {
			return r.isAssignable(source, t)
		}
		// Target is a generic forward reference - be permissive for now
		return true
	}

	// Handle parameterized forward references (for recursive generic classes)
	if sourceParamRef, ok := source.(*ParameterizedForwardReferenceType); ok {
		if targetParamRef, ok := target.(*ParameterizedForwardReferenceType); ok {
			// Both are parameterized forward references - check if they're the same class with same type args
			if sourceParamRef.ClassName != targetParamRef.ClassName {
				// Different classes relate structurally, as their instances.
				if r.ResolveClassRef != nil {
					rs, rt := r.ResolveClassRef(sourceParamRef), r.ResolveClassRef(targetParamRef)
					if so, ok := rs.(*ObjectType); ok {
						if to, ok := rt.(*ObjectType); ok {
							return r.isAssignable(so, to)
						}
					}
				}
				return false
			}
			if len(sourceParamRef.TypeArguments) != len(targetParamRef.TypeArguments) {
				return false
			}
			for i := range sourceParamRef.TypeArguments {
				if !r.isAssignable(sourceParamRef.TypeArguments[i], targetParamRef.TypeArguments[i]) {
					return false
				}
			}
			return true
		}
		// For now, be permissive when source is parameterized forward reference
		return true
	}
	if _, ok := target.(*ParameterizedForwardReferenceType); ok {
		// Target is a parameterized forward reference - be permissive for now
		// This allows object types to be assigned to forward references
		return true
	}

	// Basic rules:
	if target == Any || source == Any {
		return true
	}
	// A conditional type or indexed access that waited for something known by
	// now (fastify's reply type, written over an interface that had no members
	// yet) is what it evaluates to.
	if t := r.settledDeferred(source); t != nil {
		return r.isAssignable(t, target)
	}
	if t := r.settledDeferred(target); t != nil {
		return r.isAssignable(source, t)
	}
	// Two deferred conditional types with identical extends types and
	// related check types relate branch by branch (tsc's
	// structuredTypeRelatedTo), so one built by substitution relates to the
	// same one written out, whatever form their branches took.
	if sc, ok := source.(*ConditionalType); ok {
		if tc, ok := target.(*ConditionalType); ok && sc.ExtendsType != nil && tc.ExtendsType != nil &&
			sc.ExtendsType.Equals(tc.ExtendsType) &&
			(sc.CheckType.Equals(tc.CheckType) || r.isAssignable(sc.CheckType, tc.CheckType) || r.isAssignable(tc.CheckType, sc.CheckType)) &&
			r.isAssignable(trueBranch(sc), trueBranch(tc)) && r.isAssignable(sc.FalseType, tc.FalseType) {
			return true
		}
	}
	// A deferred conditional type relates through its branches'
	// constraints (`undefined extends O['f'] ? false : true` to boolean).
	if sc, ok := source.(*ConditionalType); ok && r.ConditionalConstraint != nil {
		if constraint := r.ConditionalConstraint(sc); constraint != nil && constraint != source && r.isAssignable(constraint, target) {
			return true
		}
	}

	if target == Unknown {
		return true
	}
	if source == Unknown {
		return target == Unknown
	}

	if source == Never {
		return true
	}

	// Type predicate results are boolean values at runtime, but carry extra
	// metadata in function return types for control-flow narrowing.
	if _, ok := source.(*TypePredicateType); ok && target == Boolean {
		return true
	}
	if sourcePred, ok := source.(*TypePredicateType); ok {
		if targetPred, ok := target.(*TypePredicateType); ok {
			return r.isAssignable(sourcePred.Type, targetPred.Type)
		}
	}

	// TypeScript compatibility: undefined is assignable to void (and null too
	// when strictNullChecks is off)
	if target == Void && (source == Undefined || (source == Null && !r.StrictNullChecks)) {
		return true
	}

	// strictNullChecks: false (TypeScript default) — null and undefined are assignable
	// to any non-never, non-void type.
	if !r.StrictNullChecks && (source == Null || source == Undefined) && target != Never && target != Void {
		return true
	}

	// Check for identical types before type-specific handling.
	if source == target {
		return true
	}

	// Template literal types (#616): a string literal is assignable when it
	// matches the pattern.
	if tlt, ok := target.(*TemplateLiteralType); ok {
		if result, decided := r.assignableToTemplateLiteral(source, tlt); decided {
			return result
		}
	}
	if _, ok := source.(*TemplateLiteralType); ok {
		if _, toTemplate := target.(*TemplateLiteralType); !toTemplate {
			return r.isAssignable(String, target) // every template literal type is a string
		}
	}

	// NonPrimitive (the `object` keyword) only accepts non-primitive types (ObjectType,
	// arrays, functions). Primitive types are NOT assignable to `object`.
	if target == NonPrimitive {
		switch source {
		case Number, String, Boolean, Symbol, BigInt, Null, Undefined, Void, Never:
			return false
		}
		switch src := source.(type) {
		case *Primitive:
			// RegExp is modelled as a primitive-like singleton but is an
			// object at runtime.
			return src == RegExp
		case *LiteralType, *TemplateLiteralType:
			return false
		case *UnionType:
			for _, m := range src.Types {
				if !r.isAssignable(m, target) {
					return false
				}
			}
			return true
		case *TypeParameterType:
			// An unconstrained type parameter may be a primitive.
			if c := typeParameterConstraint(src); c != nil {
				return r.constraintAssignable(src, c, target)
			}
			return false
		}
		return true // ObjectTypes, arrays, functions, etc.
	}

	// Every function and constructor has the Function interface's members.
	if tgt, ok := target.(*ObjectType); ok && tgt.IsFunctionInterface && IsFunctionLike(source) {
		return true
	}

	// boolean is true | false.
	if source == Boolean {
		if u, ok := target.(*UnionType); ok && unionHasBooleanLiteral(u, true) && unionHasBooleanLiteral(u, false) {
			return true
		}
	}

	// `object` has no members, so it is assignable to an object type that
	// requires none (`{ t?: string }`, `{}`).
	if source == NonPrimitive {
		if tgt, ok := target.(*ObjectType); ok && !tgt.IsCallable() && len(tgt.ConstructSigs()) == 0 && len(tgt.IndexSigs()) == 0 {
			required := false
			for name := range tgt.GetEffectiveProperties() {
				if !tgt.IsPropertyOptional(name) {
					required = true
					break
				}
			}
			if !required {
				return true
			}
		}
	}

	// A primitive, array or tuple has the members of its wrapper type, so it
	// satisfies an object type that asks only for those (`string` is a
	// `{ length: number }`).
	if tgt, ok := target.(*ObjectType); ok && r.apparentMembersAssignable(source, tgt) {
		return true
	}

	// Check using type-specific Equals method for complex types
	if source.Equals(target) {
		return true
	}

	// Enum members and their base primitives (isSimpleTypeRelatedTo): a
	// numeric/string enum member is assignable to number/string, and number
	// (or a number literal equal to a member value) is assignable to a
	// numeric enum.
	if enumAssignable(source, target) {
		return true
	}

	// Handle InstantiatedType - substitute to get concrete type and check assignability
	// Each substitution makes fresh copies of the instantiations a body
	// mentions, so a recursive generic (ReadableStream<R>'s tee() returns
	// ReadableStream<R>) never meets a visited pair again: as for
	// relatingInstances, once one generic is being expanded several levels
	// deep, assume the rest relates.
	if sourceInst, ok := source.(*InstantiatedType); ok {
		if done, ok := r.enterInstantiation(sourceInst.Generic); ok {
			defer done()
			return r.isAssignable(sourceInst.Substitute(), target)
		}
		return true
	}
	if targetInst, ok := target.(*InstantiatedType); ok {
		if done, ok := r.enterInstantiation(targetInst.Generic); ok {
			defer done()
			return r.isAssignable(source, targetInst.Substitute())
		}
		return true
	}

	// GenericType handling - for generic methods in interfaces
	// When target is a GenericType (generic method signature) and source is an ObjectType (method implementation)
	if targetGeneric, ok := target.(*GenericType); ok {
		// Signatures that declare their type parameters relate as written:
		// the target's type parameters stay opaque to a non-generic source
		// (tsc's canonical signature).
		if sourceObj, ok := source.(*ObjectType); ok && (sourceObj.IsCallable() || len(sourceObj.ConstructSigs()) > 0) && sigsDeclareTypeParams(targetGeneric.Body) {
			return r.isAssignable(source, targetGeneric.Body)
		}
		// A constructable source against a generic construct signature.
		if sourceObj, ok := source.(*ObjectType); ok && len(sourceObj.ConstructSigs()) > 0 {
			if bodyObj, ok := targetGeneric.Body.(*ObjectType); ok && len(bodyObj.ConstructSigs()) > 0 {
				if len(sourceObj.ConstructSigs()[0].ParameterTypes) == len(bodyObj.ConstructSigs()[0].ParameterTypes) {
					return true
				}
			}
		}
		// Check if source is a callable ObjectType
		if sourceObj, ok := source.(*ObjectType); ok && sourceObj.IsCallable() {
			// Get the body of the generic type (the function signature)
			if bodyObj, ok := targetGeneric.Body.(*ObjectType); ok && bodyObj.IsCallable() {
				// Compare call signatures structurally, ignoring type parameters
				sourceSigs := sourceObj.GetCallSignatures()
				bodySigs := bodyObj.GetCallSignatures()
				if len(sourceSigs) > 0 && len(bodySigs) > 0 {
					// Check if parameter counts match (simplified check)
					if len(sourceSigs[0].ParameterTypes) == len(bodySigs[0].ParameterTypes) {
						return true
					}
				}
			}
		}
		// Also handle GenericType to GenericType comparison
		if sourceGeneric, ok := source.(*GenericType); ok {
			// Compare type parameter counts and body types
			if len(sourceGeneric.TypeParameters) == len(targetGeneric.TypeParameters) &&
				r.isAssignable(sourceGeneric.Body, targetGeneric.Body) {
				return true
			}
			if sigsDeclareTypeParams(sourceGeneric.Body) && sigsDeclareTypeParams(targetGeneric.Body) {
				return r.isAssignable(sourceGeneric.Body, targetGeneric.Body)
			}
			return r.isAssignable(eraseGenericType(sourceGeneric), targetGeneric.Body)
		}
	}

	if sourceGeneric, ok := source.(*GenericType); ok {
		if targetObj, ok := target.(*ObjectType); ok {
			if targetObj.IsCallable() {
				// Signatures that declare the type parameters themselves are
				// instantiated in the context of the target's.
				if sigsDeclareTypeParams(sourceGeneric.Body) && targetSigsAreNonGeneric(targetObj) {
					return r.isAssignable(sourceGeneric.Body, targetObj)
				}
				return r.isAssignable(sourceGeneric.Body, targetObj) || r.isAssignable(eraseGenericType(sourceGeneric), targetObj)
			}
			return r.isAssignable(eraseGenericType(sourceGeneric), targetObj)
		}
	}

	// Union type handling
	sourceUnion, sourceIsUnion := source.(*UnionType)
	targetUnion, targetIsUnion := target.(*UnionType)

	if targetIsUnion {
		if sourceIsUnion {
			// Union to union: every type in source must be assignable to at least one in target
			known := literalMembers(targetUnion)
			for _, sType := range sourceUnion.Types {
				if lit, ok := sType.(*LiteralType); ok && known != nil {
					if key, ok := keyOfLiteral(lit); ok && known[key] {
						continue
					}
				}
				assignable := false
				for _, tType := range targetUnion.Types {
					if r.isAssignable(sType, tType) {
						assignable = true
						break
					}
				}
				if !assignable {
					// `keyof T` or a T relates to the whole target by its
					// constraint, as an object with a boolean member does.
					if _, isPrimitive := sType.(*Primitive); isPrimitive || !r.isAssignable(sType, target) {
						return false
					}
				}
			}
			return true
		} else {
			// Non-union to union: source must be assignable to at least one type in target
			for _, tType := range targetUnion.Types {
				if r.isAssignable(source, tType) {
					return true
				}
			}
			// A type parameter relates through its whole constraint:
			// T extends 1 | 2 is assignable to 1 | 2.
			if tp, ok := source.(*TypeParameterType); ok {
				if c := typeParameterConstraint(tp); c != nil && c != source && r.constraintAssignable(tp, c, target) {
					return true
				}
			}
			// An object with a boolean member, or one of several values that
			// tell the members of the target apart, relates as the union of
			// what it is with each value: `{ done: boolean }` to `{ done: true }
			// | { done?: false }` (tsc's typeRelatedToDiscriminatedType).
			if so, ok := source.(*ObjectType); ok {
				if parts := discriminantParts(so, targetUnion); parts != nil {
					for _, part := range parts {
						if !r.isAssignable(part, target) {
							return false
						}
					}
					return true
				}
			}
			// An intersection is assignable to the union when one of its
			// constituents is: (A | B) & (C | D) to A | B.
			if si, ok := source.(*IntersectionType); ok {
				for _, part := range si.Types {
					if r.isAssignable(part, target) {
						return true
					}
				}
				if combined := intersectionConstraint(si); combined != nil {
					return r.isAssignable(combined, target)
				}
			}
			return false
		}
	} else if sourceIsUnion {
		// Union to non-union: every type in source must be assignable to target
		for _, sType := range sourceUnion.Types {
			if !r.isAssignable(sType, target) {
				return false
			}
		}
		return true
	}

	// Intersection type handling
	sourceIntersection, sourceIsIntersection := source.(*IntersectionType)
	targetIntersection, targetIsIntersection := target.(*IntersectionType)

	if targetIsIntersection {
		// Source must be assignable to ALL types in target intersection
		weak := r.weakExempt != target && allWeakMembers(targetIntersection)
		if weak {
			if known := r.KnownObject(source); known != nil && ObjectHasMembers(known) {
				if !slices.ContainsFunc(targetIntersection.Types, func(m Type) bool {
					return ObjectsShareProperty(known, GetEffectiveType(m).(*ObjectType))
				}) {
					return false
				}
				weak = false
			}
		}
		for _, tType := range targetIntersection.Types {
			if srcObj, ok := source.(*ObjectType); ok {
				if tgtObj, ok := tType.(*ObjectType); ok {
					if !r.objectAssignable(srcObj, tgtObj, false) {
						return false
					}
					continue
				}
			}
			// tsc skips the weak-type check for a member of an intersection
			// target (it applies to the whole target, weak only when every
			// member is).
			var exempt bool
			switch tType.(type) {
			case *ObjectType, *IndexedAccessType:
				exempt = !weak
			}
			if exempt {
				prev := r.weakExempt
				r.weakExempt = tType
				ok := r.isAssignable(source, tType)
				r.weakExempt = prev
				if !ok {
					return false
				}
				continue
			}
			if !r.isAssignable(source, tType) {
				return false
			}
		}
		return true
	} else if sourceIsIntersection {
		// At least one type in source intersection must be assignable to target
		// (tsc relates each part with the weak-type check back on; only the
		// whole intersection is exempt as a member of an intersection target.)
		exempt := r.weakExempt
		r.weakExempt = nil
		for _, sType := range sourceIntersection.Types {
			if r.isAssignable(sType, target) {
				r.weakExempt = exempt
				return true
			}
		}
		r.weakExempt = exempt
		// T & U relates through the intersection of its members'
		// constraints (tsc's getConstraintOfType for an intersection):
		// T extends string | number, U extends string | undefined make a
		// string.
		if combined := intersectionConstraint(sourceIntersection); combined != nil && r.isAssignable(combined, target) {
			return true
		}
		// Otherwise the members' combined structure may satisfy an object
		// target ({a} & {b} is assignable to {a; b}).
		if tgtObj, ok := target.(*ObjectType); ok {
			if merged := r.KnownObject(sourceIntersection); merged != nil {
				return r.objectAssignable(merged, tgtObj, true)
			}
		}
		return false
	}

	// Literal type handling
	sourceLiteral, sourceIsLiteral := source.(*LiteralType)
	targetLiteral, targetIsLiteral := target.(*LiteralType)

	if sourceIsLiteral && targetIsLiteral {
		// Both literals: values must be equal
		if sourceLiteral.Value.Type() != targetLiteral.Value.Type() {
			return false
		}
		switch sourceLiteral.Value.Type() {
		case vm.TypeNull, vm.TypeUndefined:
			return true
		case vm.TypeBoolean:
			return sourceLiteral.Value.AsBoolean() == targetLiteral.Value.AsBoolean()
		case vm.TypeFloatNumber, vm.TypeIntegerNumber:
			return vm.AsNumber(sourceLiteral.Value) == vm.AsNumber(targetLiteral.Value)
		case vm.TypeString:
			return vm.AsString(sourceLiteral.Value) == vm.AsString(targetLiteral.Value)
		default:
			return false
		}
	} else if sourceIsLiteral {
		// Literal to non-literal: check if literal's primitive type is assignable
		if len(numericEnumMembers(target)) > 0 {
			return false // numeric literals relate to enums only by value (enumAssignable)
		}
		var primitiveType Type
		switch sourceLiteral.Value.Type() {
		case vm.TypeString:
			primitiveType = String
		case vm.TypeFloatNumber, vm.TypeIntegerNumber:
			primitiveType = Number
		case vm.TypeBoolean:
			primitiveType = Boolean
		case vm.TypeBigInt:
			primitiveType = BigInt

		default:
			return false
		}
		return r.isAssignable(primitiveType, target)
	} else if targetIsLiteral {
		// Non-literal to literal: generally false except for special cases
		return false
	}

	// Array type handling
	source, target = plainArray(source), plainArray(target)
	sourceArray, sourceIsArray := source.(*ArrayType)
	targetArray, targetIsArray := target.(*ArrayType)

	if sourceIsArray && targetIsArray {
		if sourceArray.ElementType == nil || targetArray.ElementType == nil {
			return false
		}
		return r.isAssignable(sourceArray.ElementType, targetArray.ElementType)
	}

	// Tuple type handling
	sourceTuple, sourceIsTuple := source.(*TupleType)
	targetTuple, targetIsTuple := target.(*TupleType)

	// Handle tuple to array assignability: [string, number] should be assignable to any[]
	if sourceIsTuple && targetIsArray {
		if targetArray.ElementType == nil {
			return false
		}
		// All tuple elements must be assignable to the array element type
		for _, tupleElementType := range sourceTuple.ElementTypes {
			if !r.isAssignable(tupleElementType, targetArray.ElementType) {
				return false
			}
		}
		if rest, ok := sourceTuple.RestElementType.(*ArrayType); ok {
			return r.isAssignable(rest.ElementType, targetArray.ElementType)
		}
		return true
	}

	if sourceIsTuple && targetIsTuple && len(targetTuple.Trailing) > 0 {
		src, rest, pairs, ok := targetTuple.WithoutTrailing(sourceTuple)
		if !ok {
			return false
		}
		for _, p := range pairs {
			if !r.isAssignable(p[0], p[1]) {
				return false
			}
		}
		return r.isAssignable(src, rest)
	}

	if sourceIsTuple && targetIsTuple {
		sourceLen := len(sourceTuple.ElementTypes)
		targetLen := len(targetTuple.ElementTypes)

		// Check each target element against source
		for i := 0; i < targetLen; i++ {
			targetElementType := targetTuple.ElementTypes[i]
			targetIsOptional := i < len(targetTuple.OptionalElements) && targetTuple.OptionalElements[i]

			if i < sourceLen {
				sourceElementType := sourceTuple.ElementTypes[i]
				if !r.isAssignable(sourceElementType, targetElementType) {
					return false
				}
			} else if !targetIsOptional {
				// Target element is required but source doesn't have it
				return false
			}
		}

		// Check if source has extra elements that target can't handle
		if sourceLen > targetLen && targetTuple.RestElementType == nil {
			return false
		}
		// The source's extra elements and its rest go into the target's
		// rest element. A rest that is not a plain array (a variadic
		// `...T`) is not related here.
		targetRest, targetRestIsArray := targetTuple.RestElementType.(*ArrayType)
		if targetTuple.RestElementType != nil && !targetRestIsArray {
			return true
		}
		for i := targetLen; i < sourceLen; i++ {
			if !r.isAssignable(sourceTuple.ElementTypes[i], targetRest.ElementType) {
				return false
			}
		}
		if sourceTuple.RestElementType != nil {
			sourceRest, ok := sourceTuple.RestElementType.(*ArrayType)
			if !ok {
				return true
			}
			if targetTuple.RestElementType == nil || !r.isAssignable(sourceRest.ElementType, targetRest.ElementType) {
				return false
			}
		}

		return true
	}

	// Object type handling
	sourceObj, sourceIsObj := source.(*ObjectType)
	targetObj, targetIsObj := target.(*ObjectType)

	// An empty object type {} (no properties, no index sigs, no call/construct sigs) is
	// essentially the TypeScript `{}` / `Object` type — any non-null, non-undefined,
	// non-never value is assignable to it. This matches strictNullChecks:false semantics.
	if targetIsObj &&
		len(targetObj.Props()) == 0 &&
		len(targetObj.IndexSigs()) == 0 &&
		len(targetObj.CallSigs()) == 0 &&
		len(targetObj.ConstructSigs()) == 0 {
		// Only exclude null/undefined/never/void (already handled above).
		if source != Never && source != Void && (!r.StrictNullChecks || (source != Null && source != Undefined)) {
			return true
		}
	}

	if sourceIsObj && targetIsObj {
		return r.objectAssignable(sourceObj, targetObj, true)
	}
	if sourceIsObj && (targetIsArray || IsReadonlyArrayLike(target)) {
		if base := ArrayHeritage(source); base != nil {
			return r.isAssignable(base, target)
		}
	}

	// Readonly type handling
	sourceReadonly, sourceIsReadonly := source.(*ReadonlyType)
	targetReadonly, targetIsReadonly := target.(*ReadonlyType)

	if sourceIsReadonly && targetIsReadonly {
		// readonly T to readonly U: T must be assignable to U
		return r.isAssignable(sourceReadonly.InnerType, targetReadonly.InnerType)
	} else if sourceIsReadonly && !targetIsReadonly {
		// A readonly array or tuple never fits a mutable one (TS4104);
		// otherwise readonly T to T is allowed (covariance).
		if IsReadonlyArrayLike(source) && isMutableArrayLike(target) {
			return false
		}
		return r.isAssignable(sourceReadonly.InnerType, target)
	} else if !sourceIsReadonly && targetIsReadonly {
		// T to readonly T: allowed (source is assignable to target inner type)
		// This is safe because we're making something more restrictive
		if r.isAssignable(source, targetReadonly.InnerType) {
			return true
		}
		// A type parameter whose constraint is itself readonly relates
		// through that constraint, readonly intact.
		if tp, ok := source.(*TypeParameterType); ok && tp.ThisOf != nil {
			return r.isAssignable(tp.ThisOf, target)
		}
		if tp, ok := source.(*TypeParameterType); ok && tp.Parameter != nil && tp.Parameter.Constraint != nil {
			return r.isAssignable(tp.Parameter.Constraint, target)
		}
		return false
	}

	// TypeParameterType handling - type parameters with the same identity are assignable
	sourceTypeParam, sourceIsTypeParam := source.(*TypeParameterType)
	targetTypeParam, targetIsTypeParam := target.(*TypeParameterType)

	if sourceIsTypeParam && targetIsTypeParam {
		// Type parameters are assignable if they refer to the same type parameter
		// Since we might have different instances of the same logical type parameter,
		// compare by name as a fallback (this is a simplification - in a full implementation
		// we'd track scoping more carefully)
		if sourceTypeParam.Parameter == targetTypeParam.Parameter {
			return true
		}
		if r.counterparts[sourceTypeParam.Parameter] == targetTypeParam.Parameter {
			return true
		}

		// Fallback: compare by name if they're different instances
		sourceName := sourceTypeParam.Parameter.Name
		targetName := targetTypeParam.Parameter.Name
		if sourceName == targetName && !sourceTypeParam.Parameter.Canonical && !targetTypeParam.Parameter.Canonical {
			// fmt.Printf("// [TypeParam Debug] Allowing name-based match: '%s'\n", sourceName)
			return true
		}

		if c := typeParameterConstraint(sourceTypeParam); c != nil {
			return r.constraintAssignable(sourceTypeParam, c, target)
		}

		return false
	}

	// Handle case where source is a type parameter and target is a concrete type
	if sourceIsTypeParam && !targetIsTypeParam {
		// Check if the source type parameter's constraint is assignable to the target
		// This handles cases like: U extends Date should be assignable to Date
		if c := typeParameterConstraint(sourceTypeParam); c != nil {
			return r.constraintAssignable(sourceTypeParam, c, target)
		}
		// If no constraint, fall back to checking if the type parameter itself can be assigned
		// (this would typically be false for concrete types)
		return false
	}

	// Note: Readonly<T> utility type is now handled via mapped type expansion
	// The expandMappedType system will convert Readonly<T> to concrete object types
	// so no special handling is needed here

	// Legacy FunctionType compatibility removed - use ObjectType with CallSignatures instead

	return false
}

func (r *Relation) signaturesRelated(sourceSigs, targetSigs []*Signature) bool {
	// tsc's signaturesRelatedTo keeps type parameters only when one
	// signature is compared with one; overload sets relate erased.
	// Instantiations of one declaration, typically a method two instances of
	// an interface share, relate signature by signature, erased: their type
	// parameters are the same.
	if sameDeclaration(sourceSigs, targetSigs) {
		// A method whose instantiations keep leading to more of itself is
		// assumed related (tsc's isDeeplyNestedType).
		decl := sourceSigs[0].TypeParameters[0]
		if r.relatingMethods[decl] >= maxRelatedNesting {
			return true
		}
		if r.relatingMethods == nil {
			r.relatingMethods = make(map[*TypeParameter]int)
		}
		r.relatingMethods[decl]++
		defer func() { r.relatingMethods[decl]-- }()
		for i, sig := range sourceSigs {
			if differentConditions(sig, targetSigs[i]) {
				return false
			}
			if !r.isSignatureAssignable(r.eraseSignature(sig), r.eraseSignature(targetSigs[i])) {
				return false
			}
		}
		return true
	}
	erase := len(sourceSigs) > 1 || len(targetSigs) > 1
	for _, targetSig := range targetSigs {
		matched := false
		if erase {
			targetSig = r.eraseSignature(targetSig)
		}
		for _, sourceSig := range sourceSigs {
			if erase {
				sourceSig = r.eraseSignature(sourceSig)
			}
			if r.isSignatureAssignable(sourceSig, targetSig) {
				matched = true
				break
			}
		}
		if !matched {
			return false
		}
	}
	return true
}

// Helper function to check signature assignability
func (r *Relation) isSignatureAssignable(source, target *Signature) bool {
	return r.isSignatureAssignableImpl(source, target, false)
}

// isSignatureAssignableForCallbackArgument is like isSignatureAssignable but
// additionally tolerates a `void` actual return type on the source signature,
// matching TypeScript's special-casing of void-returning callbacks: "a
// void-returning function can have any other return type in its actual
// implementation... calling it without using the return value is common."
// (see the TS handbook section on the void type). This is only used when
// checking a function literal/value used as a call argument (e.g. the
// callback passed to Array.prototype.forEach), not for general function-type
// assignability, so it doesn't loosen plain variable/property assignments.
func (r *Relation) isSignatureAssignableForCallbackArgument(source, target *Signature) bool {
	return r.isSignatureAssignableImpl(source, target, true)
}

// sigMinArgs is TypeScript's getMinArgumentCount for a Signature: the index
// just past the last required fixed parameter.
func sigMinArgs(sig *Signature) int {
	n := len(sig.ParameterTypes)
	for n > 0 && n-1 < len(sig.OptionalParams) && sig.OptionalParams[n-1] {
		n--
	}
	// Trailing parameters that accept void may be omitted by callers.
	for n > 0 && acceptsVoid(sig.ParameterTypes[n-1]) {
		n--
	}
	return n
}

// sigRestElement returns the element type of a signature's rest parameter.
func sigRestElement(sig *Signature) Type {
	if sig.RestParameterType == nil {
		return nil
	}
	switch r := sig.RestParameterType.(type) {
	case *ArrayType:
		return r.ElementType
	case *ReadonlyType:
		if a, ok := r.InnerType.(*ArrayType); ok {
			return a.ElementType
		}
	}
	return Any
}

// sigMentionsGenericInstance reports whether a signature's parameter or
// return types (shallowly) instantiate a generic type: substituting into
// those can expand recursive generics without end.
func sigMentionsGenericInstance(sig *Signature) bool {
	var mentions func(t Type, depth int) bool
	mentions = func(t Type, depth int) bool {
		if t == nil || depth > 2 {
			return false
		}
		switch tt := t.(type) {
		case *InstantiatedType:
			return true
		case *ArrayType:
			return mentions(tt.ElementType, depth+1)
		case *UnionType:
			for _, m := range tt.Types {
				if mentions(m, depth+1) {
					return true
				}
			}
		case *ObjectType:
			if tt.Instantiates != nil || len(tt.GenericArgs) > 0 || tt.GenericName != "" || tt.lazySource != nil {
				return true
			}
			for _, name := range tt.PropertyNames() {
				if mentions(tt.Props()[name], depth+1) {
					return true
				}
			}
			for _, cs := range tt.CallSigs() {
				for _, p := range cs.ParameterTypes {
					if mentions(p, depth+1) {
						return true
					}
				}
				if mentions(cs.ReturnType, depth+1) {
					return true
				}
			}
		}
		return false
	}
	for _, p := range sig.ParameterTypes {
		if mentions(p, 0) {
			return true
		}
	}
	return mentions(sig.RestParameterType, 0) || mentions(sig.ReturnType, 0)
}

// rawTypeAtPosition is the declared type of the i-th argument position (an
// optional parameter's undefined is not added), for inference.
func rawTypeAtPosition(sig *Signature, i int) Type {
	if i < len(sig.ParameterTypes) {
		return sig.ParameterTypes[i]
	}
	return sigRestElement(sig)
}

// sigTypeAtPosition mirrors tryGetTypeAtPosition: the type of the i-th
// argument position, falling back to the rest element type.
func (r *Relation) sigTypeAtPosition(sig *Signature, i int) Type {
	if i < len(sig.ParameterTypes) {
		pt := sig.ParameterTypes[i]
		// Under strictNullChecks an optional parameter also accepts undefined.
		if r.StrictNullChecks && i < len(sig.OptionalParams) && sig.OptionalParams[i] && pt != nil {
			return NewUnionType(pt, Undefined)
		}
		return pt
	}
	return sigRestElement(sig)
}

// EraseSignatureTypeParams replaces a signature's own type parameters with
// any (a permissive stand-in for TypeScript's instantiateSignatureInContextOf).
func EraseSignatureTypeParams(sig *Signature) *Signature {
	return (&Relation{}).eraseSignature(sig)
}

// InstantiateSignatureInContextOf instantiates a generic source signature
// for relating it to target, like tsc (a generic target's own parameters
// stay opaque, as in its canonical signature): each type parameter is
// inferred from the target parameter at a position where the source
// parameter mentions it directly, as an array element or as a plain
// object member. An inference that
// violates the constraint, or none at all, falls back to the constraint, or
// to unknown when there is none.
func (r *Relation) InstantiateSignatureInContextOf(source, target *Signature) *Signature {
	if source == nil || len(source.TypeParameters) == 0 {
		return source
	}
	inferred := make(map[*TypeParameter]Type, len(source.TypeParameters))
	var infer func(sp, tp Type, depth int)
	infer = func(sp, tp Type, depth int) {
		if sp == nil || tp == nil || depth > 3 {
			return
		}
		switch s := sp.(type) {
		case *TypeParameterType:
			if _, seen := inferred[s.Parameter]; !seen {
				inferred[s.Parameter] = tp
			}
		case *ArrayType:
			if ta, ok := tp.(*ArrayType); ok {
				infer(s.ElementType, ta.ElementType, depth+1)
			}
		case *ReadonlyType:
			infer(s.InnerType, ReadonlyInner(tp), depth+1)
		case *TupleType:
			if tt, ok := tp.(*TupleType); ok && len(tt.ElementTypes) == len(s.ElementTypes) {
				for i := range s.ElementTypes {
					infer(s.ElementTypes[i], tt.ElementTypes[i], depth+1)
				}
				infer(s.RestElementType, tt.RestElementType, depth+1)
			}
		case *ConditionalType:
			// Types that wait for a parameter infer part from part.
			if tc, ok := tp.(*ConditionalType); ok {
				infer(s.CheckType, tc.CheckType, depth+1)
				infer(s.ExtendsType, tc.ExtendsType, depth+1)
				infer(s.TrueType, tc.TrueType, depth+1)
				infer(s.FalseType, tc.FalseType, depth+1)
			}
		case *KeyofType:
			if tk, ok := tp.(*KeyofType); ok {
				infer(s.OperandType, tk.OperandType, depth+1)
			}
		case *IndexedAccessType:
			if ti, ok := tp.(*IndexedAccessType); ok {
				infer(s.ObjectType, ti.ObjectType, depth+1)
				infer(s.IndexType, ti.IndexType, depth+1)
			}
		case *InstantiatedType:
			if ti, ok := tp.(*InstantiatedType); ok && ti.Generic == s.Generic && len(ti.TypeArguments) == len(s.TypeArguments) {
				for i := range s.TypeArguments {
					infer(s.TypeArguments[i], ti.TypeArguments[i], depth+1)
				}
			}
		case *ObjectType:
			to, ok := tp.(*ObjectType)
			if !ok {
				return
			}
			// Instantiations of one generic: infer from the type arguments
			// (walking their members can expand without end).
			if s.Instantiates != nil || to.Instantiates != nil {
				if s.Instantiates == to.Instantiates && len(s.GenericArgs) == len(to.GenericArgs) {
					for i := range s.GenericArgs {
						infer(s.GenericArgs[i], to.GenericArgs[i], depth+1)
					}
				}
				return
			}
			// Function types: parameters and return, (arg: T) => U from
			// (arg: string) => number, matched against the target's last
			// signature as tsc does for overloads.
			inferSigs := func(sourceSigs, targetSigs []*Signature) bool {
				if len(sourceSigs) != 1 || len(targetSigs) == 0 {
					return false
				}
				ss, ts := sourceSigs[0], targetSigs[len(targetSigs)-1]
				for i := range ss.ParameterTypes {
					infer(ss.ParameterTypes[i], rawTypeAtPosition(ts, i), depth+1)
				}
				infer(ss.ReturnType, ts.ReturnType, depth+1)
				return true
			}
			if inferSigs(s.CallSigs(), to.CallSigs()) || inferSigs(s.ConstructSigs(), to.ConstructSigs()) {
				return
			}
			// Plain object members: { a: T } from { a: string }.
			if len(s.CallSigs()) > 0 || len(s.ConstructSigs()) > 0 {
				return
			}
			for _, name := range s.PropertyNames() {
				if tpt, has := to.Props()[name]; has {
					infer(s.Props()[name], tpt, depth+1)
				}
			}
		}
	}
	n := len(source.ParameterTypes)
	if len(target.ParameterTypes) > n {
		n = len(target.ParameterTypes)
	}
	for i := 0; i < n; i++ {
		var sp Type
		if i < len(source.ParameterTypes) {
			sp = source.ParameterTypes[i]
		} else {
			sp = sigRestElement(source)
		}
		infer(sp, rawTypeAtPosition(target, i), 0)
	}
	if source.RestParameterType != nil && target.RestParameterType != nil {
		infer(source.RestParameterType, target.RestParameterType, 0)
	}
	if len(inferred) < len(source.TypeParameters) {
		// What no parameter determines is inferred from the return types.
		fromParameters := maps.Clone(inferred)
		infer(source.ReturnType, target.ReturnType, 0)
		maps.Copy(inferred, fromParameters)
	}
	subs := make(map[*TypeParameter]Type, len(source.TypeParameters))
	for _, tp := range source.TypeParameters {
		if tp == nil {
			continue
		}
		t, ok := inferred[tp]
		constraint := r.constraintIn(source, tp)
		if constraint != nil && len(inferred) > 0 {
			// `T extends { value: T }` constrains what T is inferred as.
			constraint = substituteType(constraint, inferred)
		}
		if ok && t != nil && (constraint == nil || r.isAssignable(t, constraint)) {
			subs[tp] = t
		} else if constraint != nil {
			subs[tp] = constraint
		} else {
			subs[tp] = Unknown
		}
	}
	out := substituteSignature(source, subs)
	out.ParameterNames = source.ParameterNames
	return out
}

// ReadonlyInner is what `readonly` applies to in t, or t itself.
func ReadonlyInner(t Type) Type {
	if ro, ok := t.(*ReadonlyType); ok {
		return ro.InnerType
	}
	return t
}

// constraintIn is the constraint of tp, a type parameter sig declares, as sig
// was instantiated: in Events<Mine>, the K of `on<K extends keyof E>` is
// constrained by keyof Mine.
func (r *Relation) constraintIn(sig *Signature, tp *TypeParameter) Type {
	if tp.Constraint == nil || len(sig.OuterSubstitution) == 0 || r.SubstituteNames == nil {
		return tp.Constraint
	}
	return r.SubstituteNames(tp.Constraint, sig.OuterSubstitution)
}

// canonicalSignature replaces a generic signature's type parameters with
// fresh canonical ones, which relate only to themselves, and returns the
// substitution it made.
func (r *Relation) canonicalSignature(sig *Signature) (*Signature, map[*TypeParameter]Type) {
	if sig == nil || len(sig.TypeParameters) == 0 {
		return sig, nil
	}
	subs := make(map[*TypeParameter]Type, len(sig.TypeParameters))
	fresh := make([]*TypeParameter, len(sig.TypeParameters))
	for i, tp := range sig.TypeParameters {
		fresh[i] = &TypeParameter{Name: tp.Name, Constraint: r.constraintIn(sig, tp), Default: tp.Default, Index: tp.Index, Canonical: true}
		subs[tp] = &TypeParameterType{Parameter: fresh[i]}
	}
	for _, tp := range fresh {
		if tp.Constraint != nil {
			tp.Constraint = substituteType(tp.Constraint, subs)
		}
	}
	out := substituteSignature(sig, subs)
	out.ParameterNames = sig.ParameterNames
	out.TypeParameters = fresh
	return out, subs
}

// sameDeclaration reports whether the generic signatures a and b are, one by
// one, instantiations of the same declarations.
func sameDeclaration(a, b []*Signature) bool {
	if len(a) == 0 || len(a) != len(b) {
		return false
	}
	for i, sig := range a {
		if sig == nil || b[i] == nil || len(sig.TypeParameters) == 0 || !slices.Equal(sig.TypeParameters, b[i].TypeParameters) {
			return false
		}
	}
	return true
}

// differentConditions reports whether a and b, instantiations of one generic
// signature, return conditional types that check the signature's own type
// parameter against different types: `<T>() => T extends L ? 1 : 2` with
// different L. Erased they would be the same; in tsc the alias or interface
// they come from is invariant in L.
func differentConditions(a, b *Signature) bool {
	ca, ok := a.ReturnType.(*ConditionalType)
	cb, isCond := b.ReturnType.(*ConditionalType)
	if !ok || !isCond || ca.ExtendsType == nil || cb.ExtendsType == nil {
		return false
	}
	own := make(map[*TypeParameter]Type, len(a.TypeParameters))
	for _, tp := range a.TypeParameters {
		own[tp] = nil
	}
	check, ok := ca.CheckType.(*TypeParameterType)
	if !ok {
		return false
	}
	if _, isOwn := own[check.Parameter]; !isOwn || !ca.CheckType.Equals(cb.CheckType) {
		return false
	}
	return !MentionsAnyTypeParameter(ca.ExtendsType, own) && !MentionsAnyTypeParameter(cb.ExtendsType, own) &&
		!ca.ExtendsType.Equals(cb.ExtendsType)
}

// settledDeferred is what t evaluates to if t is a conditional type or an
// indexed access that can be decided, and nil otherwise. One that comes to
// any stays as it is: that is also what a type that cannot be computed gives,
// and it would relate to everything.
func (r *Relation) settledDeferred(t Type) Type {
	switch t.(type) {
	case *ConditionalType, *IndexedAccessType:
	default:
		return nil
	}
	if r.Settle == nil {
		return nil
	}
	settled := r.Settle(t)
	switch settled.(type) {
	case *ConditionalType, *IndexedAccessType:
		return nil
	}
	if settled == Any {
		return nil
	}
	return settled
}

// eraseSignature is sig with any for its type parameters (tsc's
// getErasedSignature).
func (r *Relation) eraseSignature(sig *Signature) *Signature {
	if sig == nil || len(sig.TypeParameters) == 0 {
		return sig
	}
	// Cached like tsc's erasedSignatureCache. A struct copy of sig keeps
	// erasedOf pointing at sig, so it computes its own.
	if sig.erasedOf == sig {
		return sig.erased
	}
	subs := make(map[*TypeParameter]Type, len(sig.TypeParameters))
	for _, tp := range sig.TypeParameters {
		subs[tp] = Any
	}
	out := substituteSignature(sig, subs)
	if r.Settle != nil {
		for i, t := range out.ParameterTypes {
			out.ParameterTypes[i] = r.Settle(t)
		}
		out.ReturnType = r.Settle(out.ReturnType)
	}
	out.ParameterNames = sig.ParameterNames
	sig.erased, sig.erasedOf = out, sig
	return out
}

// isSignatureAssignableImpl follows compareSignaturesRelated: the source may
// not require more arguments than the target can supply, parameters are
// compared pairwise (bivariantly), and the return type is covariant unless
// the target returns void/any.
func (r *Relation) isSignatureAssignableImpl(source, target *Signature, tolerateVoidSourceReturn bool) bool {
	return r.signatureRelated(source, target, tolerateVoidSourceReturn, notCallback)
}

// pairTypeParameters makes the type parameters of source and target, two
// generic signatures with as many each, relate to each other until the
// function it returns is called: `<U>() => IOption<U>` is a
// `<B>() => IOption<B>`. A parameter goes with the one that has the type of the
// same argument, else with the one declared in the same place.
func (r *Relation) pairTypeParameters(source, target *Signature) func() {
	if slices.Equal(source.TypeParameters, target.TypeParameters) {
		return func() {}
	}
	saved := r.counterparts
	r.counterparts = maps.Clone(saved)
	if r.counterparts == nil {
		r.counterparts = make(map[*TypeParameter]*TypeParameter)
	}
	left := slices.Clone(source.TypeParameters)
	free := slices.Clone(target.TypeParameters)
	pair := func(s, t *TypeParameter) {
		i, j := slices.Index(left, s), slices.Index(free, t)
		if s == nil || t == nil || i < 0 || j < 0 {
			return
		}
		left[i], free[j] = nil, nil
		r.counterparts[s], r.counterparts[t] = t, s
	}
	for i := range min(len(source.ParameterTypes), len(target.ParameterTypes)) {
		s, ok1 := source.ParameterTypes[i].(*TypeParameterType)
		t, ok2 := target.ParameterTypes[i].(*TypeParameterType)
		if ok1 && ok2 {
			pair(s.Parameter, t.Parameter)
		}
	}
	for i, s := range source.TypeParameters {
		pair(s, target.TypeParameters[i])
	}
	// What target's parameter may be has to be allowed for source's.
	for _, sp := range source.TypeParameters {
		tp := r.counterparts[sp]
		if sp == nil || tp == nil {
			continue
		}
		allowed := r.constraintIn(source, sp)
		if allowed == nil || allowed == Any || allowed == Unknown {
			continue
		}
		if given := r.constraintIn(target, tp); given == nil || given == Any || !r.isAssignable(given, allowed) {
			delete(r.counterparts, sp)
			delete(r.counterparts, tp)
		}
	}
	return func() { r.counterparts = saved }
}

// callbackMode tells how signatureRelated relates two signatures that are the
// types of a callback parameter (tsc's SignatureCheckMode).
type callbackMode int

const (
	notCallback callbackMode = iota
	strictCallback
	// bivariantCallback is a callback a method takes: its return types relate
	// in either direction too, or `interface Foo<T> { add(cb: () => T): void }`
	// would not be covariant in T.
	bivariantCallback
)

// signatureRelated is the signature relation.
func (r *Relation) signatureRelated(source, target *Signature, tolerateVoidSourceReturn bool, callback callbackMode) bool {
	if source == nil || target == nil {
		return source == target
	}
	if source == target {
		return true
	}

	switch {
	case len(source.TypeParameters) > 0 && len(source.TypeParameters) == len(target.TypeParameters) && sigMentionsGenericInstance(source):
		// Both generic over recursive generic instances: substituting
		// either way can expand without end, so the signatures are related
		// as written, each type parameter standing for its counterpart.
		defer r.pairTypeParameters(source, target)()
	case callback == notCallback && (len(target.TypeParameters) == 0 || !sigMentionsGenericInstance(source)):
		var subs map[*TypeParameter]Type
		target, subs = r.canonicalSignature(target)
		if len(subs) > 0 && len(source.TypeParameters) == 0 {
			// A function contextually typed by target has target's own type
			// parameters in its parameters and return type.
			names := source.ParameterNames
			source = substituteSignature(source, subs)
			source.ParameterNames = names
		}
		source = r.InstantiateSignatureInContextOf(source, target)
	default:
		source = r.eraseSignature(source)
	}
	source, target = source.WithExpandedRest(), target.WithExpandedRest()
	strict := r.StrictFunctionTypes && target.StrictVariance

	related := func(i int, sp, tp Type) bool {
		if callback != notCallback {
			// A callback's parameters are output positions of the method or
			// function it is passed to.
			return r.isAssignable(tp, sp)
		}
		return r.paramRelated(source, target, i, sp, tp, strict)
	}

	targetHasRest := target.RestParameterType != nil
	if !targetHasRest && sigMinArgs(source) > len(target.ParameterTypes) {
		return false
	}

	n := len(source.ParameterTypes)
	if len(target.ParameterTypes) > n {
		n = len(target.ParameterTypes)
	}
	for i := 0; i < n; i++ {
		sp := r.sigTypeAtPosition(source, i)
		tp := r.sigTypeAtPosition(target, i)
		if sp == nil || tp == nil {
			continue
		}
		if !related(i, sp, tp) {
			return false
		}
	}
	if source.RestParameterType != nil && targetHasRest {
		sp, tp := sigRestElement(source), sigRestElement(target)
		if sp != nil && tp != nil && !related(n, sp, tp) {
			return false
		}
	}

	// A void/any return type on the target accepts any source return.
	if target.ReturnType == Void || target.ReturnType == Any {
		return true
	}
	// A void-returning callback argument is assignable regardless of what
	// specific return type the parameter's function type declares, since the
	// caller (e.g. forEach) ignores the return value.
	if tolerateVoidSourceReturn && source.ReturnType == Void {
		return true
	}

	if callback == bivariantCallback && r.isAssignable(target.ReturnType, source.ReturnType) {
		return true
	}
	return r.isAssignable(source.ReturnType, target.ReturnType)
}

// Helper function removed - FunctionType deprecated, use ObjectType with CallSignatures

// acceptsVoid reports whether a parameter type admits `void` (void itself or a
// union containing it), which makes a trailing parameter omittable.
func acceptsVoid(t Type) bool { return AcceptsVoid(t) }

// AcceptsVoid is the exported form of acceptsVoid.
func AcceptsVoid(t Type) bool {
	if t == Void {
		return true
	}
	if u, ok := t.(*UnionType); ok {
		for _, m := range u.Types {
			if m == Void {
				return true
			}
		}
	}
	return false
}

// IsWeakObject reports whether an object type is "weak": it declares at least
// one property, every declared property is optional, and it has no call,
// construct or index signatures (TypeScript's isWeakType).
func IsWeakObject(t *ObjectType) bool {
	if t == nil || len(t.CallSigs()) > 0 || len(t.ConstructSigs()) > 0 || len(t.IndexSigs()) > 0 {
		return false
	}
	props := t.GetEffectiveProperties()
	if len(props) == 0 {
		return false
	}
	for name := range props {
		if !t.IsPropertyOptional(name) {
			return false
		}
	}
	return true
}

// ObjectHasMembers reports whether an object type has any property or
// call/construct signature (the source condition of the weak type check).
func ObjectHasMembers(t *ObjectType) bool {
	return len(t.GetEffectiveProperties()) > 0 || len(t.CallSigs()) > 0 || len(t.ConstructSigs()) > 0
}

// ObjectsShareProperty reports whether two object types have a property name
// in common (TypeScript's hasCommonProperties).
func ObjectsShareProperty(a, b *ObjectType) bool {
	bProps := b.GetEffectiveProperties()
	for name := range a.GetEffectiveProperties() {
		if _, ok := bProps[name]; ok {
			return true
		}
	}
	return false
}

// objectAssignable relates two object types structurally. checkWeak enables
// the weak-type (no common properties) rule, which TypeScript skips when the
// target is a constituent of an intersection.
func (r *Relation) objectAssignable(sourceObj, targetObj *ObjectType, checkWeak bool) bool {
	if r.sameGenericWithLooserArgs(sourceObj, targetObj, 0) {
		return true
	}
	// Copies of one non-generic class's instance type (made by substitution
	// or rebinding, sharing its metadata) are the same nominal type, however
	// differently their members have been settled since.
	if sm := sourceObj.ClassMeta; sm != nil && sm == targetObj.ClassMeta && sm.IsClassInstance &&
		len(sourceObj.GenericArgs) == 0 && len(targetObj.GenericArgs) == 0 {
		return true
	}
	if !constructorVisibilitiesCompatible(sourceObj, targetObj) {
		return false
	}
	// Relating Grow<A> to Grow<B> relates their next(): Grow<Wrap<A>> to
	// Grow<Wrap<B>>, and so on without end. Like tsc's isDeeplyNestedType,
	// once instantiations of one generic are being related several levels
	// deep on both sides, assume the rest relates.
	sg, tg := sourceObj.Instantiates, targetObj.Instantiates
	if sg != nil && sg == tg && !r.variances.markerInstances[sourceObj] && !r.variances.markerInstances[targetObj] {
		if related, decided := r.relatedByVariance(sg, sourceObj.GenericArgs, targetObj.GenericArgs); decided {
			return related
		}
	}
	if sg != nil && tg != nil {
		if r.relatingInstances[sg] >= maxRelatedNesting && r.relatingInstances[tg] >= maxRelatedNesting {
			return true
		}
		if r.relatingInstances == nil {
			r.relatingInstances = make(map[*GenericType]int)
		}
		r.relatingInstances[sg]++
		r.relatingInstances[tg]++
		defer func() {
			r.relatingInstances[sg]--
			r.relatingInstances[tg]--
		}()
	}
	// Check that all required properties in target exist in source and are assignable
	targetProps := targetObj.GetEffectiveProperties()
	sourceProps := sourceObj.GetEffectiveProperties()

	// Weak type detection: a target whose properties are all optional
	// demands that the source share at least one of them.
	if checkWeak && Type(targetObj) != r.weakExempt && IsWeakObject(targetObj) && ObjectHasMembers(sourceObj) && !ObjectsShareProperty(sourceObj, targetObj) {
		return false
	}

	// Declaration order, as tsc: the first failing property ends the check,
	// and which members (and lazily instantiated graphs) get related must
	// not depend on map order.
	for _, propName := range orderedPropertyNames(targetObj, targetProps) {
		targetPropType := targetProps[propName]
		targetOptional := targetObj.IsPropertyOptional(propName)
		if isStaticPrivateName(targetObj, propName) {
			continue
		}
		// Private and protected members are nominal: the source must derive
		// from the class that declares them.
		if !nonPublicMembersRelated(sourceObj, targetObj, propName) {
			return false
		}
		sourcePropType, exists := sourceProps[propName]
		if !exists && !targetOptional {
			sourcePropType = r.ObjectMember(propName)
			exists = sourcePropType != nil
		}
		if !exists {
			if !targetOptional {
				return false
			}
			continue
		}
		// An optional source property never satisfies a required one,
		// strictNullChecks or not (tsc's propertiesRelatedTo).
		if sourceObj.IsPropertyOptional(propName) && !targetOptional {
			return false
		}
		if r.StrictNullChecks {
			if targetOptional {
				targetPropType = NewUnionType(targetPropType, Undefined)
			}
		}
		// A class member's `this` is the source being related (tsc
		// instantiates both sides' this types with the source).
		sourcePropType = bindPolymorphicThis(sourcePropType, sourceObj)
		targetPropType = bindPolymorphicThis(targetPropType, sourceObj)
		if !r.isAssignable(sourcePropType, targetPropType) {
			return false
		}
	}

	if !r.indexSignaturesRelated(sourceObj, targetObj, sourceProps) {
		return false
	}

	// Call and construct signatures: every target signature must be
	// matched by some source signature (signaturesRelatedTo).
	if !r.signaturesRelated(sourceObj.CallSigs(), targetObj.CallSigs()) ||
		!r.signaturesRelated(sourceObj.ConstructSigs(), targetObj.ConstructSigs()) {
		return false
	}
	// An abstract constructor cannot stand in for a concrete one.
	if src, tgt := sourceObj.ConstructSigs(), targetObj.ConstructSigs(); len(src) > 0 && len(tgt) > 0 &&
		src[0].IsAbstract && !tgt[0].IsAbstract {
		return false
	}

	return true
}

// paramRelated compares the parameters of source and target at position i, of
// types sp and tp. Under strict variance the target parameter must be
// assignable to the source parameter; otherwise either direction suffices.
// Parameters both declared as callbacks are related as signatures, with their
// own parameters compared as what the callback is given.
func (r *Relation) paramRelated(source, target *Signature, i int, sp, tp Type, strict bool) bool {
	sourceCallback, sourceNullable := callbackParameter(source, i, sp)
	targetCallback, targetNullable := callbackParameter(target, i, tp)
	if sourceCallback != nil && targetCallback != nil && sourceNullable == targetNullable {
		mode := bivariantCallback
		if strict {
			mode = strictCallback
		}
		return r.signatureRelated(targetCallback, sourceCallback, false, mode)
	}
	return r.isAssignable(tp, sp) || !strict && r.isAssignable(sp, tp)
}

// soleCallSignature is the signature of a function type that is nothing else.
func soleCallSignature(t Type) *Signature {
	if obj, ok := t.(*ObjectType); ok && len(obj.CallSigs()) == 1 && len(obj.Props()) == 0 {
		return obj.CallSigs()[0]
	}
	return nil
}

// enumAssignable implements the enum <-> primitive relations. It returns true
// only when the relation holds; callers fall through to other rules otherwise.
func enumAssignable(source, target Type) bool {
	if em, ok := source.(*EnumMemberType); ok {
		if lit, ok := target.(*LiteralType); ok {
			return enumMemberHasValue(em, lit)
		}
		switch em.Value.(type) {
		case string:
			if target == String {
				return true
			}
		default:
			if target == Number {
				return true
			}
		}
	}
	members := numericEnumMembers(target)
	if len(members) == 0 {
		return false
	}
	if source == Number {
		return true
	}
	if lit, ok := source.(*LiteralType); ok {
		switch lit.Value.Type() {
		case vm.TypeFloatNumber, vm.TypeIntegerNumber:
			n := vm.AsNumber(lit.Value)
			for _, m := range members {
				if v, ok := m.Value.(int); ok && float64(v) == n {
					return true
				}
			}
		}
	}
	return false
}

// enumMemberHasValue reports whether lit is the literal type of em's value,
// to which the member is assignable (`let x: "a" = E.a`).
func enumMemberHasValue(em *EnumMemberType, lit *LiteralType) bool {
	switch v := em.Value.(type) {
	case string:
		return lit.Value.IsString() && lit.Value.ToString() == v
	case int:
		return lit.Value.IsNumber() && vm.AsNumber(lit.Value) == float64(v)
	case float64:
		return lit.Value.IsNumber() && vm.AsNumber(lit.Value) == v
	}
	return false
}

// numericEnumMembers returns the members of a numeric enum member type or a
// union consisting solely of numeric enum members.
func numericEnumMembers(t Type) []*EnumMemberType {
	switch tt := t.(type) {
	case *EnumMemberType:
		if _, ok := tt.Value.(int); ok {
			return []*EnumMemberType{tt}
		}
	case *UnionType:
		var out []*EnumMemberType
		for _, m := range tt.Types {
			em, ok := m.(*EnumMemberType)
			if !ok {
				return nil
			}
			if _, ok := em.Value.(int); !ok {
				return nil
			}
			out = append(out, em)
		}
		return out
	}
	return nil
}

// sigsDeclareTypeParams reports whether t is a plain function type whose
// call signatures all declare their own type parameters.
func sigsDeclareTypeParams(t Type) bool {
	bo, ok := t.(*ObjectType)
	if !ok || len(bo.Props()) > 0 || len(bo.IndexSigs()) > 0 || len(bo.ConstructSigs()) > 0 || len(bo.CallSigs()) == 0 {
		return false
	}
	for _, sig := range bo.CallSigs() {
		if len(sig.TypeParameters) == 0 {
			return false
		}
	}
	return true
}

// targetSigsAreNonGeneric reports whether none of t's call signatures is
// generic.
func targetSigsAreNonGeneric(t *ObjectType) bool {
	for _, sig := range t.CallSigs() {
		if len(sig.TypeParameters) > 0 {
			return false
		}
	}
	return true
}

// eraseGenericType replaces a generic type's own parameters with any in its
// body (a permissive stand-in for instantiating it in the context of the type
// it is related to).
func eraseGenericType(g *GenericType) Type {
	subs := make(map[*TypeParameter]Type, len(g.TypeParameters))
	for _, tp := range g.TypeParameters {
		subs[tp] = Any
	}
	// A generic function type's signatures declare the parameters
	// themselves, which would shadow the substitution.
	if bo, ok := g.Body.(*ObjectType); ok && len(bo.Props()) == 0 && len(bo.IndexSigs()) == 0 &&
		len(bo.ConstructSigs()) == 0 && len(bo.CallSigs()) > 0 {
		out := NewObjectType()
		for _, sig := range bo.CallSigs() {
			erased := substituteSignature(sig, subs)
			erased.ParameterNames = sig.ParameterNames
			out.WithCallSignature(erased)
		}
		return out
	}
	return substituteType(g.Body, subs)
}

// findIndexSignature returns the signature of obj (or its base types) that
// applies to keys of keyType: a string signature covers numeric keys too.
func findIndexSignature(obj *ObjectType, keyType Type) *IndexSignature {
	var stringSig, anySig *IndexSignature
	var visit func(o *ObjectType, depth int) *IndexSignature
	visit = func(o *ObjectType, depth int) *IndexSignature {
		if depth > 8 {
			return nil
		}
		for _, sig := range o.IndexSigs() {
			if sig == nil || sig.IsMapped || sig.Synthetic {
				continue
			}
			switch {
			case sig.KeyType == keyType:
				return sig
			case sig.KeyType == String && keyType != Symbol && stringSig == nil:
				stringSig = sig
			case sig.KeyType == Any && anySig == nil:
				anySig = sig
			}
		}
		for _, base := range o.Bases() {
			if bo, ok := base.(*ObjectType); ok {
				if sig := visit(bo, depth+1); sig != nil {
					return sig
				}
			}
		}
		return nil
	}
	if sig := visit(obj, 0); sig != nil {
		return sig
	}
	if keyType == Number || keyType == String {
		if stringSig != nil {
			return stringSig
		}
	}
	return anySig
}

// indexSignaturesRelated is TypeScript's indexSignaturesRelatedTo: every index
// signature of the target needs a related signature in the source or, when
// the source has none, an implicit one made from its properties (only for
// object literal and type literal types, never interfaces or classes).
func (r *Relation) indexSignaturesRelated(sourceObj, targetObj *ObjectType, sourceProps map[string]Type) bool {
	return r.indexSignaturesRelatedBy(sourceObj, targetObj, sourceProps, r.isAssignable)
}

// symbolMemberRelated reports whether source, if it has the member named by the
// unique symbol target stands for, has it with a related type.
// FIXME: tsc rejects a source without the member too.
func symbolMemberRelated(source *ObjectType, target *IndexSignature, related func(source, target Type) bool) bool {
	if target == nil || target.SymbolName == "" || target.KeyType != Symbol || target.ValueType == nil {
		return true
	}
	for _, sig := range source.IndexSigs() {
		if sig != nil && sig.SymbolName == target.SymbolName && sig.KeyType == Symbol && sig.ValueType != nil {
			return related(sig.ValueType, target.ValueType)
		}
	}
	return true
}

// isSymbolName reports whether name is the key of a member named by a symbol.
func isSymbolName(name string) bool {
	return strings.HasPrefix(name, "@@symbol:")
}

// indexSignaturesRelatedBy is indexSignaturesRelated with the relation to
// compare the value types by.
func (r *Relation) indexSignaturesRelatedBy(sourceObj, targetObj *ObjectType, sourceProps map[string]Type, related func(source, target Type) bool) bool {
	hasStringIndex := false
	for _, tIdx := range targetObj.IndexSigs() {
		hasStringIndex = hasStringIndex || tIdx != nil && tIdx.KeyType == String
	}
	for _, tIdx := range targetObj.IndexSigs() {
		if !symbolMemberRelated(sourceObj, tIdx, related) {
			return false
		}
		if tIdx == nil || tIdx.IsMapped || tIdx.Synthetic || tIdx.ValueType == nil {
			continue
		}
		if tIdx.KeyType != String && tIdx.KeyType != Number && tIdx.KeyType != Any && tIdx.KeyType != Symbol {
			continue
		}
		if hasStringIndex && tIdx.ValueType == Any {
			// Any object type fits { [x: string]: any }, an interface too.
			continue
		}
		if sIdx := findIndexSignature(sourceObj, tIdx.KeyType); sIdx != nil {
			if sIdx.ValueType == nil || !related(sIdx.ValueType, tIdx.ValueType) {
				return false
			}
			continue
		}
		if sourceObj.IsInterface || sourceObj.ClassMeta != nil ||
			len(sourceObj.CallSigs()) > 0 || len(sourceObj.ConstructSigs()) > 0 {
			if tIdx.KeyType == Symbol {
				// FIXME: tsc rejects these too.
				continue
			}
			// No implicit index signature: tolerate only when nothing is declared
			// that could violate it (an empty source relates vacuously).
			if len(sourceProps) == 0 {
				continue
			}
			return false
		}
		if tIdx.KeyType == Symbol {
			// Members named by unique symbols are kept as a synthetic signature.
			for _, sIdx := range sourceObj.IndexSigs() {
				if sIdx != nil && sIdx.Synthetic && sIdx.KeyType == Symbol && !related(sIdx.ValueType, tIdx.ValueType) {
					return false
				}
			}
		}
		for _, name := range orderedPropertyNames(sourceObj, sourceProps) {
			pt := sourceProps[name]
			if tIdx.KeyType == Number && !isNumericName(name) || tIdx.KeyType == Symbol && !isSymbolName(name) {
				continue
			}
			// An optional property's missing value does not count against a
			// string index signature (membersRelatedToIndexer), unless its
			// type is undefined itself.
			if r.StrictNullChecks && sourceObj.IsPropertyOptional(name) {
				if tIdx.KeyType == Number || pt == Undefined {
					pt = NewUnionType(pt, Undefined)
				} else if u, ok := pt.(*UnionType); ok {
					kept := make([]Type, 0, len(u.Types))
					for _, m := range u.Types {
						if m != Undefined {
							kept = append(kept, m)
						}
					}
					if len(kept) > 0 && len(kept) < len(u.Types) {
						pt = NewUnionType(kept...)
					}
				}
			}
			if !related(pt, tIdx.ValueType) {
				return false
			}
		}
	}
	return true
}

func isNumericName(name string) bool {
	if name == "" {
		return false
	}
	for _, ch := range name {
		if ch < '0' || ch > '9' {
			return false
		}
	}
	return true
}

// typeParameterConstraint returns the meaningful constraint of a type
// parameter. An unconstrained parameter (the checker records `any`) or one
// constrained to `unknown` has no constraint that could make it assignable to
// anything other than any/unknown.
func typeParameterConstraint(tp *TypeParameterType) Type {
	if tp.ThisOf != nil {
		return tp.ThisOf
	}
	c := tp.Parameter.Constraint
	if c == nil || c == Any || c == Unknown {
		return nil
	}
	return c
}

// constraintAssignable relates the type parameter tp to target through its
// constraint c, as itself and as tp sees it: with `this` in its members being tp
// (tsc's structuredTypeRelatedToWorker tries both).
func (r *Relation) constraintAssignable(tp *TypeParameterType, c, target Type) bool {
	if r.isAssignable(c, target) {
		return true
	}
	if r.WithThis == nil {
		return false
	}
	own := r.WithThis(c, tp, "")
	return own != c && r.isAssignable(own, target)
}

// ownThis is the intersection t with `this` in its members' members being t.
func (r *Relation) ownThis(t *IntersectionType) *IntersectionType {
	if r.WithThis != nil {
		if own, ok := r.WithThis(t, t, "").(*IntersectionType); ok {
			return own
		}
	}
	return t
}

// mergeIntersectionObjects flattens an intersection of object types into one
// object type that has all of their members, or returns nil when a member is
// not an object type.
func mergeIntersectionObjects(inter *IntersectionType) *ObjectType {
	merged := &ObjectType{
		Properties:         make(map[string]Type),
		OptionalProperties: make(map[string]bool),
	}
	for _, m := range inter.Types {
		obj, ok := m.(*ObjectType)
		if !ok {
			return nil
		}
		effective := obj.GetEffectiveProperties()
		for _, name := range obj.EffectivePropertyNames() {
			pt := effective[name]
			if prev, exists := merged.Props()[name]; exists {
				merged.SetProperty(name, NewIntersectionType(prev, pt))
				if !obj.IsPropertyOptional(name) {
					merged.OptionalProps()[name] = false
				}
				continue
			}
			merged.SetProperty(name, pt)
			merged.OptionalProps()[name] = obj.IsPropertyOptional(name)
		}
		merged.Materialize()
		merged.CallSignatures = append(merged.CallSigs(), obj.CallSigs()...)
		merged.Materialize()
		merged.ConstructSignatures = append(merged.ConstructSigs(), obj.ConstructSigs()...)
		merged.Materialize()
		merged.IndexSignatures = append(merged.IndexSigs(), obj.IndexSigs()...)
	}
	return merged
}

// KnownObject is the object of the members of an object type or an
// intersection of them, or nil when they are not known.
func (r *Relation) KnownObject(t Type) *ObjectType {
	switch tt := t.(type) {
	case *ObjectType:
		return tt
	case *IntersectionType:
		return mergeIntersectionObjects(r.withKnownMembers(r.ownThis(tt)))
	}
	return nil
}

// withKnownMembers is inter with the object of what is known of its members in
// place of each generic one: W & { n: number } has the members of W's
// constraint (tsc's getPropertyOfType, which reads apparent types).
func (r *Relation) withKnownMembers(inter *IntersectionType) *IntersectionType {
	if r.KnownMembers == nil {
		return inter
	}
	members := slices.Clone(inter.Types)
	for i, m := range members {
		switch m.(type) {
		case *TypeParameterType, *MappedType, *ConditionalType, *IndexedAccessType:
			if obj := r.KnownMembers(m); obj != nil {
				members[i] = obj
			}
		}
	}
	return &IntersectionType{Types: members}
}

// NonPublicMemberOwner returns the identity of the class that declares a private
// or protected instance member name of obj, looking through base types.
func NonPublicMemberOwner(obj *ObjectType, name string) (string, bool) {
	return nonPublicMemberOwner(obj, name, 0)
}

// nonPublicMemberOwner returns the identity of the class that declares a
// private or protected instance member of obj (looking through base types).
func nonPublicMemberOwner(obj *ObjectType, name string, depth int) (string, bool) {
	owner, _, found := nonPublicMember(obj, name, depth)
	return owner, found
}

// nonPublicMember is nonPublicMemberOwner plus the member's access level.
func nonPublicMember(obj *ObjectType, name string, depth int) (string, AccessModifier, bool) {
	if obj == nil || depth > 8 {
		return "", AccessPublic, false
	}
	if obj.ClassMeta != nil {
		if info := obj.ClassMeta.GetMemberAccess(name); info != nil && !info.IsStatic {
			if info.AccessLevel != AccessPublic {
				return classIdentity(obj.ClassMeta), info.AccessLevel, true
			}
			return "", AccessPublic, false
		}
	}
	for _, base := range obj.Bases() {
		if bo, ok := resolveBaseType(base).(*ObjectType); ok {
			if owner, level, found := nonPublicMember(bo, name, depth+1); found {
				return owner, level, true
			}
		}
	}
	return "", AccessPublic, false
}

// classIdentity names a class declaration: two classes of the same name in
// different scopes are different classes.
func classIdentity(meta *ClassMetadata) string {
	if meta.DeclEnd == 0 {
		return meta.ClassName
	}
	return meta.ClassName + "@" + meta.DeclFile + ":" + strconv.Itoa(meta.DeclStart)
}

// nonPublicMembersRelated applies tsc's accessibility rules for property name
// (propertiesRelatedTo): a private member on either side must be the same
// declaration on both, a protected target member needs a source deriving
// from its class, and a protected source member cannot satisfy a public one.
func nonPublicMembersRelated(source, target *ObjectType, name string) bool {
	tOwner, tLevel, tFound := nonPublicMember(target, name, 0)
	sOwner, sLevel, sFound := nonPublicMember(source, name, 0)
	if !sFound && !tFound {
		return true
	}
	switch {
	case tLevel == AccessPrivate || sLevel == AccessPrivate:
		return sFound && tFound && sOwner == tOwner
	case tFound:
		return classDerivesFrom(source, tOwner, 0)
	default:
		return false // protected in source, public in target
	}
}

// isStaticPrivateName reports whether name is a static `#x` of the class obj
// constructs. Relations ignore those (tsc's isStaticPrivateIdentifierProperty):
// nothing outside the class can read them through its type.
func isStaticPrivateName(obj *ObjectType, name string) bool {
	return strings.HasPrefix(name, "#") && obj.IsClassConstructor()
}

// classDerivesFrom reports whether obj is an instance of the named class or of
// a class derived from it.
func classDerivesFrom(obj *ObjectType, className string, depth int) bool {
	if obj == nil || depth > 8 {
		return false
	}
	if obj.ClassMeta != nil && classIdentity(obj.ClassMeta) == className {
		return true
	}
	for _, base := range obj.Bases() {
		if bo, ok := resolveBaseType(base).(*ObjectType); ok && classDerivesFrom(bo, className, depth+1) {
			return true
		}
	}
	return false
}

// IsReadonlyArrayLike reports whether t is `readonly T[]` or a readonly tuple.
func IsReadonlyArrayLike(t Type) bool {
	ro, ok := t.(*ReadonlyType)
	if !ok {
		return false
	}
	switch ro.InnerType.(type) {
	case *ArrayType, *TupleType:
		return true
	}
	return false
}

// isMutableArrayLike reports whether t is a mutable array or tuple type.
func isMutableArrayLike(t Type) bool {
	switch t.(type) {
	case *ArrayType, *TupleType:
		return true
	}
	return false
}

// apparentMembersAssignable reports whether source's apparent type (the wrapper
// prototype of a primitive, array or tuple) satisfies the plain object type tgt.
func (r *Relation) apparentMembersAssignable(source Type, tgt *ObjectType) bool {
	if r.PrimitivePrototypeMembers == nil || tgt.IsCallable() || len(tgt.ConstructSigs()) > 0 {
		return false
	}
	// A numeric index signature (`ArrayLike<T>`) reads the elements of an
	// array, a tuple or a string.
	if sigs := tgt.IndexSigs(); len(sigs) > 0 {
		var element Type
		element = ElementOf(source)
		if element == nil {
			return false
		}
		for _, sig := range sigs {
			if sig.KeyType != Number || !r.isAssignable(element, sig.ValueType) {
				return false
			}
		}
	}
	kind := ""
	switch src := source.(type) {
	case *ArrayType, *TupleType:
		kind = "array"
	case *EnumMemberType:
		// An enum member's apparent type is its base primitive's wrapper.
		if _, isString := src.Value.(string); isString {
			kind = "string"
		} else {
			kind = "number"
		}
	case *LiteralType:
		switch src.Value.Type() {
		case vm.TypeString:
			kind = "string"
		case vm.TypeFloatNumber, vm.TypeIntegerNumber:
			kind = "number"
		case vm.TypeBoolean:
			kind = "boolean"
		}
	default:
		switch source {
		case String:
			kind = "string"
		case Number:
			kind = "number"
		case Boolean:
			kind = "boolean"
		case BigInt:
			kind = "bigint"
		case Symbol:
			kind = "symbol"
		}
	}
	if kind == "" {
		return false
	}
	var element Type
	if kind == "array" {
		element = ElementOf(source)
		if element == Unknown {
			element = Never // an empty array literal
		}
	}
	members := r.PrimitivePrototypeMembers(kind, element)
	if members == nil {
		return false
	}
	props := tgt.GetEffectiveProperties()
	shared := false
	for _, name := range SortedPropertyNames(props) {
		want := props[name]
		have, ok := members[name]
		if name == "length" && (kind == "string" || kind == "array") {
			have, ok = Number, true
		}
		if ok {
			shared = true
		}
		if tgt.IsPropertyOptional(name) {
			continue
		}
		if !ok {
			return false
		}
		have = ElementMethod(have, element)
		if _, generic := have.(*GenericType); generic || want == nil {
			continue
		}
		if !r.isAssignable(have, want) {
			return false
		}
	}
	// A weak target (all optional) needs at least one member in common.
	if IsWeakObject(tgt) && !shared {
		return false
	}
	return true
}

// ObjectMember is the type of the member every object has by name, from
// Object.prototype; nil if there is none.
func (r *Relation) ObjectMember(name string) Type {
	if name == "constructor" {
		return Any // FIXME: the global Function
	}
	if r.PrototypeMethods == nil {
		return nil
	}
	return r.PrototypeMethods("object", name)
}

// sameGenericWithLooserArgs reports whether source is assignable to target
// without a structural walk because both instantiate the same generic:
// source itself with every target argument any, unknown or identical (or
// the source argument any), or a
// base class of source with every target argument any or unknown (a derived
// class may override members incompatibly, which only the structural check
// sees). ZodString to ZodTypeAny = ZodType<any, any, any> is the case this
// is for: walking zod's members met mapped types this relation cannot
// expand. Anything else is left to the structural check.
func (r *Relation) sameGenericWithLooserArgs(source, target *ObjectType, depth int) bool {
	g := target.Instantiates
	if g == nil || depth > 16 || source == nil {
		return false
	}
	if source.Instantiates == g && len(source.GenericArgs) == len(target.GenericArgs) {
		for i, ta := range target.GenericArgs {
			if ta == Any || ta == Unknown && r.takesUnknown(g, i) {
				continue
			}
			// An any argument relates to every other but never in either
			// direction, whatever the parameter's variance (tsc relates two
			// references to one generic by their arguments).
			if depth == 0 && source.GenericArgs[i] == Any && ta != Never {
				continue
			}
			if depth > 0 || (ta != source.GenericArgs[i] && !ta.Equals(source.GenericArgs[i])) {
				return false
			}
		}
		return true
	}
	for _, base := range source.Bases() {
		switch b := base.(type) {
		case *ObjectType:
			if r.sameGenericWithLooserArgs(b, target, depth+1) {
				return true
			}
		case *InstantiatedType:
			if b.Generic == g && len(b.TypeArguments) == len(target.GenericArgs) && r.allAnyOrUnknown(g, target.GenericArgs) {
				return true
			}
			if bo, isObj := b.Substitute().(*ObjectType); isObj && r.sameGenericWithLooserArgs(bo, target, depth+1) {
				return true
			}
		}
	}
	return false
}

// takesUnknown reports whether every instance of g is one with unknown for its
// i-th argument: not where the parameter is only taken, as a function property's
// parameter is. It is assumed where g cannot be measured.
func (r *Relation) takesUnknown(g *GenericType, i int) bool {
	if r.variances.measuring[g] {
		return true
	}
	vs := r.variancesOf(g)
	return i >= len(vs) || vs[i]&(covariant|independent|unmeasurable) != 0
}

func (r *Relation) allAnyOrUnknown(g *GenericType, args []Type) bool {
	for i, t := range args {
		if t != Any && (t != Unknown || !r.takesUnknown(g, i)) {
			return false
		}
	}
	return true
}

// simplifyKeyof expands `keyof O` for a concrete object type O (a
// `keyof typeof C` written before C was declared, resolved since) to the
// union of O's property names.
func simplifyKeyof(t Type) Type {
	kt, ok := t.(*KeyofType)
	if !ok {
		return t
	}
	obj, ok := kt.OperandType.(*ObjectType)
	if !ok || len(obj.IndexSigs()) > 0 {
		return t
	}
	names := obj.PropertyNames()
	if len(names) == 0 {
		return Never
	}
	keys := make([]Type, len(names))
	for i, name := range names {
		keys[i] = obj.KeyType(name)
	}
	return NewUnionType(keys...)
}

// unionHasBooleanLiteral reports whether u has the boolean literal v.
func unionHasBooleanLiteral(u *UnionType, v bool) bool {
	for _, m := range u.Types {
		if lt, ok := m.(*LiteralType); ok && lt.Value.Type() == vm.TypeBoolean && lt.Value.AsBoolean() == v {
			return true
		}
	}
	return false
}

// IsFunctionLike reports whether t has call or construct signatures.
func IsFunctionLike(t Type) bool {
	switch tt := t.(type) {
	case *ObjectType:
		return len(tt.CallSigs()) > 0 || len(tt.ConstructSigs()) > 0
	case *GenericType:
		return IsFunctionLike(tt.Body)
	case *IntersectionType:
		for _, m := range tt.Types {
			if IsFunctionLike(m) {
				return true
			}
		}
	}
	return false
}

// homomorphicMappedRelated relates generic homomorphic mapped types
// ({ [P in keyof M]: M[P] }, where M is a type parameter T or another such
// mapped type over T) to T and to each other, following tsc's
// structuredTypeRelatedTo:
//   - T is related to { [P in keyof T]: T[P] }, and to T[P] over any other
//     keys, unless the target removes optionality (-?);
//   - a mapped type over T is related to T unless it makes properties
//     optional (+?, also through a mapped type it wraps);
//   - two mapped types over T relate when the source is no more optional
//     than the target (getCombinedMappedTypeOptionality) and the target
//     admits undefined wherever the source template adds it;
//   - an empty object type is related to a mapped type that adds ?.
//
// A template counts as T[P] also as a conditional type whose branches are
// each never or T[P] (NonNullable<T[P]>). Other shapes are left undecided.
func homomorphicMappedRelated(source, target Type) (related, decided bool) {
	if tm, ok := target.(*MappedType); ok {
		if sp, ok := source.(*TypeParameterType); ok && tm.NameType == nil && tm.OptionalModifier != "-" && isIndexedBy(tm.ValueType, sp, tm.TypeParameter) {
			// Whatever its keys: T is an Omit<T, K>, and a Pick<T, K>.
			return true, true
		}
		x, tNarrowed, ok := mappedRoot(tm)
		if !ok {
			return false, false
		}
		if so, ok := source.(*ObjectType); ok && tm.OptionalModifier == "+" && isEmptyObject(so) {
			return true, true
		}
		if sp, ok := source.(*TypeParameterType); ok && sameTypeParam(sp, x) && tm.OptionalModifier != "-" && !tNarrowed {
			if inner, isMapped := mappedModifiersType(tm).(*MappedType); isMapped {
				return homomorphicMappedRelated(source, inner)
			}
			return true, true
		}
		if sm, ok := source.(*MappedType); ok {
			sx, sNarrowed, ok := mappedRoot(sm)
			if !ok || !sameTypeParam(sx, x) {
				return false, false
			}
			if tNarrowed && !sNarrowed {
				// A narrowed target template (NonNullable<T[P]>) accepts
				// only a source narrowed the same way.
				return false, true
			}
			so, to := combinedOptionality(sm), combinedOptionality(tm)
			sourceAddsUndefined := innerOptional(sm)
			targetAdmitsUndefined := to == 1
			return so <= to && (!sourceAddsUndefined || targetAdmitsUndefined), true
		}
		return false, false
	}
	if tp, ok := target.(*TypeParameterType); ok {
		if sm, ok := source.(*MappedType); ok {
			if sx, _, ok := mappedRoot(sm); ok && sameTypeParam(sx, tp) {
				return combinedOptionality(sm) != 1, true
			}
		}
	}
	return false, false
}

// mappedModifiersType returns M when mt is { [P in keyof M]: ... }. An
// instantiated wrapper such as Partial<Readonly<T>> may keep keyof T as its
// constraint and index the wrapped mapped type in its template
// ({ [P in keyof T]?: Readonly<T>[P] }); M is then that mapped type.
func mappedModifiersType(mt *MappedType) Type {
	k, ok := mt.ConstraintType.(*KeyofType)
	if !ok {
		return nil
	}
	if ia, ok := mt.ValueType.(*IndexedAccessType); ok {
		if inner, ok := ia.ObjectType.(*MappedType); ok && inner != mt {
			if innerKey, ok := mappedModifiersType(inner).(*TypeParameterType); ok {
				if tp, ok := k.OperandType.(*TypeParameterType); ok && sameTypeParam(innerKey, tp) {
					return inner
				}
			}
			if ik, ok := inner.ConstraintType.(*KeyofType); ok && ik.OperandType == k.OperandType {
				return inner
			}
		}
	}
	return k.OperandType
}

// mappedRoot follows a homomorphic mapped type down to the type parameter T
// it maps over: each level must be { [P in keyof M]: M[P] }, where the
// outermost template may also be narrowed (a conditional whose branches
// are each never or M[P]).
func mappedRoot(mt *MappedType) (root *TypeParameterType, narrowed bool, ok bool) {
	for depth := 0; depth < 8; depth++ {
		if mt.NameType != nil {
			return nil, false, false
		}
		m := mappedModifiersType(mt)
		if m == nil {
			return nil, false, false
		}
		if !isIndexedBy(mt.ValueType, m, mt.TypeParameter) {
			if depth > 0 || !isNarrowedIndex(mt.ValueType, m, mt.TypeParameter) {
				return nil, false, false
			}
			narrowed = true
		}
		switch mm := m.(type) {
		case *TypeParameterType:
			return mm, narrowed, true
		case *MappedType:
			mt = mm
		default:
			return nil, false, false
		}
	}
	return nil, false, false
}

// combinedOptionality is tsc's getCombinedMappedTypeOptionality: a mapped
// type's own ?/-? modifier, else that of the mapped type it wraps.
func combinedOptionality(mt *MappedType) int {
	for depth := 0; depth < 8; depth++ {
		if o := mappedOptionality(mt); o != 0 {
			return o
		}
		inner, ok := mappedModifiersType(mt).(*MappedType)
		if !ok {
			return 0
		}
		mt = inner
	}
	return 0
}

// innerOptional reports whether the mapped type mt wraps makes properties
// optional, so mt's template M[P] includes undefined.
func innerOptional(mt *MappedType) bool {
	inner, ok := mappedModifiersType(mt).(*MappedType)
	return ok && combinedOptionality(inner) == 1
}

func sameTypeParam(a, b *TypeParameterType) bool {
	if a == nil || b == nil || a.Parameter == nil || b.Parameter == nil {
		return false
	}
	return a.Parameter == b.Parameter || (a.Parameter.Name == b.Parameter.Name && !a.Parameter.Canonical && !b.Parameter.Canonical)
}

// isIndexedBy reports whether t is m[P] for the mapped type's key P.
func isIndexedBy(t Type, m Type, key string) bool {
	ia, ok := t.(*IndexedAccessType)
	if !ok {
		return false
	}
	switch obj := ia.ObjectType.(type) {
	case *TypeParameterType:
		mp, ok := m.(*TypeParameterType)
		if !ok || !sameTypeParam(obj, mp) {
			return false
		}
	default:
		if ia.ObjectType != m {
			return false
		}
	}
	idx, ok := ia.IndexType.(*TypeParameterType)
	return ok && idx.Parameter != nil && idx.Parameter.Name == key
}

// isNarrowedIndex reports whether t is a conditional type whose branches
// are each never or m[P].
func isNarrowedIndex(t Type, m Type, key string) bool {
	ct, ok := t.(*ConditionalType)
	if !ok {
		return false
	}
	branch := func(b Type) bool { return b == Never || isIndexedBy(b, m, key) }
	return branch(ct.TrueType) && branch(ct.FalseType)
}

func mappedOptionality(mt *MappedType) int {
	switch mt.OptionalModifier {
	case "+":
		return 1
	case "-":
		return -1
	}
	return 0
}

func isEmptyObject(o *ObjectType) bool {
	return len(o.Props()) == 0 && len(o.CallSigs()) == 0 && len(o.ConstructSigs()) == 0 && len(o.IndexSigs()) == 0 && !o.IsClassInstance()
}

// IsEmptyObjectType reports whether o is the empty object type `{}`.
func IsEmptyObjectType(o *ObjectType) bool {
	return isEmptyObject(o) && len(o.Bases()) == 0
}

// constructorVisibilitiesCompatible is tsc's rule for relating two class
// constructor types: any constructor is assignable to a private one, a
// public or protected one to a protected one, and only a public one to a
// public one. Constructor types not declared by classes always relate.
func constructorVisibilitiesCompatible(source, target *ObjectType) bool {
	sm, tm := source.ClassMeta, target.ClassMeta
	if sm == nil || tm == nil || !sm.IsClassConstructor || !tm.IsClassConstructor {
		return true
	}
	if len(source.ConstructSigs()) == 0 || len(target.ConstructSigs()) == 0 {
		return true
	}
	switch tm.ConstructorAccess {
	case AccessPrivate:
		return true
	case AccessProtected:
		return sm.ConstructorAccess != AccessPrivate
	}
	return sm.ConstructorAccess == AccessPublic
}

// bindPolymorphicThis replaces the polymorphic `this` of a class member's
// type with receiver. Only `this` written as a member's type or a method's
// parameter or return type (m(): this) is looked for.
func bindPolymorphicThis(t Type, receiver Type) Type {
	if !mentionsThisShallow(t) {
		return t
	}
	return substituteTypeMemo(t, map[*TypeParameter]Type{PolymorphicThis: receiver}, make(map[*ObjectType]*ObjectType))
}

func mentionsThisShallow(t Type) bool {
	isThis := func(t Type) bool {
		if tp, ok := t.(*TypeParameterType); ok {
			return tp.Parameter == PolymorphicThis
		}
		if u, ok := t.(*UnionType); ok {
			for _, m := range u.Types {
				if tp, ok := m.(*TypeParameterType); ok && tp.Parameter == PolymorphicThis {
					return true
				}
			}
		}
		return false
	}
	if isThis(t) {
		return true
	}
	// An optional member's `(() => this) | undefined`.
	if u, ok := t.(*UnionType); ok {
		for _, m := range u.Types {
			if _, isObj := m.(*ObjectType); isObj && mentionsThisShallow(m) {
				return true
			}
		}
		return false
	}
	o, ok := t.(*ObjectType)
	if !ok {
		return false
	}
	for _, sig := range o.CallSigs() {
		if isThis(sig.ReturnType) || isThis(sig.RestParameterType) {
			return true
		}
		for _, p := range sig.ParameterTypes {
			if isThis(p) {
				return true
			}
		}
	}
	return false
}

// literalKeys reports whether t is a literal key or a union of them.
func literalKeys(t Type) bool {
	switch tt := t.(type) {
	case *LiteralType:
		return true
	case *UnionType:
		for _, m := range tt.Types {
			if _, ok := m.(*LiteralType); !ok {
				return false
			}
		}
		return len(tt.Types) > 0
	}
	return false
}

// noInferArg is X for a NoInfer<X> reference, else nil.
func noInferArg(t Type) Type {
	if ref, ok := t.(*GenericTypeAliasForwardReference); ok && ref.AliasName == "NoInfer" && len(ref.TypeArguments) == 1 {
		return ref.TypeArguments[0]
	}
	return nil
}

// discriminantParts splits an object type on its first required property that
// is `boolean`, or a union of unit types telling the members of target apart,
// into the object types that property has one value in; nil when it has none,
// or when that makes too many (tsc stops at 25).
func discriminantParts(obj *ObjectType, target *UnionType) []*ObjectType {
	if len(obj.BaseTypes) > 0 || obj.ClassMeta != nil {
		return nil
	}
	effective := obj.GetEffectiveProperties()
	split, combinations := "", 1
	var values []Type
	for _, name := range obj.EffectivePropertyNames() {
		if obj.IsPropertyOptional(name) {
			continue
		}
		units := unitMembers(effective[name])
		if len(units) < 2 || effective[name] != Boolean && !Discriminates(target, name) {
			continue
		}
		if split == "" {
			split, values = name, units
		}
		combinations *= len(units)
	}
	if split == "" || combinations > 25 && effective[split] != Boolean {
		return nil
	}
	parts := make([]*ObjectType, len(values))
	for i, value := range values {
		part := &ObjectType{
			Properties:         make(map[string]Type),
			OptionalProperties: make(map[string]bool),
		}
		for _, other := range obj.EffectivePropertyNames() {
			if other == split {
				part.SetProperty(other, value)
			} else {
				part.SetProperty(other, effective[other])
				part.OptionalProps()[other] = obj.IsPropertyOptional(other)
			}
		}
		part.Materialize()
		part.CallSignatures = append(part.CallSigs(), obj.CallSigs()...)
		part.ConstructSignatures = append(part.ConstructSigs(), obj.ConstructSigs()...)
		part.IndexSignatures = append(part.IndexSigs(), obj.IndexSigs()...)
		parts[i] = part
	}
	return parts
}

// unitMembers lists the values of a boolean or of a union of unit types; nil
// for any other type.
func unitMembers(t Type) []Type {
	if t == Boolean {
		return []Type{TrueType, FalseType}
	}
	u, ok := t.(*UnionType)
	if !ok {
		return nil
	}
	var units []Type
	for _, m := range u.Types {
		switch {
		case m == Boolean:
			units = append(units, TrueType, FalseType)
		case IsUnitType(m):
			units = append(units, m)
		default:
			return nil
		}
	}
	return units
}

// IsUnitType reports whether t has a single value.
func IsUnitType(t Type) bool {
	switch t.(type) {
	case *LiteralType, *EnumMemberType:
		return true
	}
	return t == Null || t == Undefined
}

// Discriminates reports whether a member of target has a unit type, or a
// union of them, for name.
func Discriminates(target *UnionType, name string) bool {
	return slices.ContainsFunc(target.Types, func(m Type) bool {
		obj, ok := GetEffectiveType(m).(*ObjectType)
		if !ok {
			return false
		}
		t := obj.GetEffectiveProperties()[name]
		return t != nil && (IsUnitType(t) || unitMembers(t) != nil)
	})
}

// allWeakMembers reports whether every member of an intersection is a weak
// object type (tsc's isWeakType of an intersection).
func allWeakMembers(t *IntersectionType) bool {
	for _, m := range t.Types {
		o, ok := GetEffectiveType(m).(*ObjectType)
		if !ok || !IsWeakObject(o) {
			return false
		}
	}
	return true
}

// relateAliasRefs relates references to two different generic aliases
// (`Foo<T> = T | { x: Foo<T> }`, `Bar<U> = U | { x: Bar<U> }`) through their
// instantiations. Each expansion makes fresh copies, so past a few nested
// expansions of one alias the rest is assumed related, as tsc's
// isDeeplyNestedType does.
func (r *Relation) relateAliasRefs(source, target *GenericTypeAliasForwardReference) bool {
	if r.ResolveAliasRef == nil {
		return false
	}
	if r.expandingAliases[source.AliasName] >= maxRelatedNesting || r.expandingAliases[target.AliasName] >= maxRelatedNesting {
		return true
	}
	if r.expandingAliases == nil {
		r.expandingAliases = make(map[string]int)
	}
	r.expandingAliases[source.AliasName]++
	r.expandingAliases[target.AliasName]++
	defer func() {
		r.expandingAliases[source.AliasName]--
		r.expandingAliases[target.AliasName]--
	}()
	rs, rt := r.ResolveAliasRef(source), r.ResolveAliasRef(target)
	if rs == nil || rt == nil {
		return false
	}
	if _, isRef := rs.(*GenericTypeAliasForwardReference); isRef {
		return false
	}
	if _, isRef := rt.(*GenericTypeAliasForwardReference); isRef {
		return false
	}
	return r.isAssignable(rs, rt)
}

// importedDeclaration is the type ref, a reference to a type of a module in an
// import cycle with the one that made it, stands for once that is declared,
// else nil. Only a reference without type arguments is followed: it names one
// type, where the instances of a recursive generic never end.
func (r *Relation) importedDeclaration(ref *GenericTypeAliasForwardReference) Type {
	if ref.Scope == nil || len(ref.TypeArguments) > 0 || r.ResolveAliasRef == nil {
		return nil
	}
	t := r.ResolveAliasRef(ref)
	if t == nil {
		return nil
	}
	if _, still := t.(*GenericTypeAliasForwardReference); still {
		return nil
	}
	return t
}

// intersectionConstraint is the intersection of an intersection's members
// with each type parameter replaced by its constraint and each `keyof X` by
// string | number | symbol, or nil when no member is generic that way.
func intersectionConstraint(it *IntersectionType) Type {
	parts := make([]Type, 0, len(it.Types))
	generic := false
	for _, m := range it.Types {
		switch mt := m.(type) {
		case *TypeParameterType:
			if mt.Parameter == nil || mt.Parameter.Constraint == nil || mt.Parameter == PolymorphicThis {
				return nil
			}
			c := mt.Parameter.Constraint
			// Follow a chain of type parameters (U extends T extends X).
			for depth := 0; depth < 8; depth++ {
				ctp, ok := c.(*TypeParameterType)
				if !ok || ctp.Parameter == nil || ctp.Parameter.Constraint == nil {
					break
				}
				c = ctp.Parameter.Constraint
			}
			if _, isKeyof := c.(*KeyofType); isKeyof {
				c = NewUnionType(String, Number, Symbol)
			}
			if _, isTP := c.(*TypeParameterType); isTP || c == Unknown || c == Any {
				return nil
			}
			parts = append(parts, c)
			generic = true
		case *KeyofType:
			parts = append(parts, NewUnionType(String, Number, Symbol))
			generic = true
		default:
			parts = append(parts, m)
		}
	}
	if !generic {
		return nil
	}
	combined := NewIntersectionType(parts...)
	if _, still := combined.(*IntersectionType); still {
		// Only a reduced constraint (a union or primitive) says more than
		// its members did.
		return nil
	}
	return combined
}
