package types

import (
	"fmt"
	"maps"
	"slices"
	"strings"
)

// TypeParameter represents a generic type parameter (e.g., T in Array<T> or function<T>)
type TypeParameter struct {
	Name       string // The parameter name (e.g., "T", "U", "K", "V")
	Constraint Type   // Optional constraint (e.g., T extends string), nil if unconstrained
	Default    Type   // Optional default type (e.g., T = string), nil if no default
	Index      int    // Position in the type parameter list (0-based)
	// Const is the `const` modifier: arguments inferred from are typed as if
	// written `as const`.
	Const bool
	// In and Out are the variance annotations.
	In, Out bool
	// Canonical marks a fresh copy standing for a generic target
	// signature's own parameter while relating it (tsc's canonical
	// signature): it is related only to itself, never matched by name.
	Canonical bool
}

func (tp *TypeParameter) String() string {
	var result strings.Builder
	result.WriteString(tp.Name)
	if tp.Constraint != nil && tp.Constraint != Any {
		result.WriteString(" extends ")
		result.WriteString(tp.Constraint.String())
	}
	if tp.Default != nil {
		result.WriteString(" = ")
		result.WriteString(tp.Default.String())
	}
	return result.String()
}

// TypeParameterType represents a reference to a type parameter within a generic type or function
// This is what gets used inside the generic body (e.g., the "T" in "return x: T")
type TypeParameterType struct {
	Parameter *TypeParameter // Reference to the parameter definition
	// ThisOf is, for `this` in an interface's declaration, the interface:
	// what `this` is known to be there (tsc's constraint of a this type).
	ThisOf *ObjectType
	// Spread tells that it was written `[...T]`, which is T but has an array
	// literal it is inferred from be a tuple.
	Spread bool
}

func (t *TypeParameterType) String() string {
	return t.Parameter.Name
}

func (t *TypeParameterType) Equals(other Type) bool {
	if o, ok := other.(*TypeParameterType); ok {
		// Two type parameter types are equal if they reference the same parameter
		return t.Parameter == o.Parameter
	}
	return false
}

func (t *TypeParameterType) typeNode() {}

// GenericType represents a generic type definition (before instantiation)
// This is the "template" that gets instantiated with concrete types
type GenericType struct {
	Name           string           // Name of the generic type (e.g., "Array", "Promise")
	TypeParameters []*TypeParameter // The type parameters (e.g., [T] for Array<T>)
	Body           Type             // The body type that may contain TypeParameterType references
	// InstanceType is, for a generic class's constructor, the generic of its
	// instances: what the class name means in a type position. An exported
	// generic class is exported as its constructor.
	InstanceType *GenericType
}

func (g *GenericType) String() string {
	if g.Name == "Function" {
		// An anonymous generic function type: `<T>(x: T) => T`.
		if obj, ok := g.Body.(*ObjectType); ok && len(obj.CallSigs()) == 1 && len(obj.ConstructSigs()) == 0 && len(obj.Props()) == 0 && len(obj.IndexSigs()) == 0 {
			sig := *obj.CallSigs()[0]
			if len(sig.TypeParameters) == 0 {
				sig.TypeParameters = g.TypeParameters
			}
			return sig.String()
		}
	}
	paramNames := make([]string, len(g.TypeParameters))
	for i, param := range g.TypeParameters {
		paramNames[i] = param.String()
	}
	return fmt.Sprintf("%s<%s>", g.Name, strings.Join(paramNames, ", "))
}

func (g *GenericType) Equals(other Type) bool {
	return g.equalsIn(other, nil)
}

func (g *GenericType) equalsIn(other Type, s *equalsState) bool {
	o, ok := other.(*GenericType)
	if !ok {
		return false
	}
	if g == o || g.Body == o.Body && g.Name == o.Name && len(g.TypeParameters) == len(o.TypeParameters) {
		return true
	}
	if g.Name != o.Name || len(g.TypeParameters) != len(o.TypeParameters) {
		return false
	}
	// Anonymous generic function types (`<T>(x: T) => T[]`) all share
	// the name "Function"; they are related structurally instead.
	if g.Name == "Function" {
		return false
	}
	// So are two instances of one generic method: the then of Promise<number>
	// and that of Promise<string> differ in what was substituted.
	if fn, ok := g.Body.(*ObjectType); ok && g.InstanceType == nil && fn.IsCallable() {
		return slices.Equal(g.TypeParameters, o.TypeParameters) && equalsIn(g.Body, o.Body, s)
	}
	// FIXME: two declarations of one name are taken for the same.
	return true
}

func (g *GenericType) typeNode() {}

// InstantiatedType represents a generic type with concrete type arguments
// This is what you get when you write Array<string> - an instantiation of the Array generic
type InstantiatedType struct {
	Generic       *GenericType // The generic type being instantiated
	TypeArguments []Type       // The concrete type arguments (e.g., [string] for Array<string>)
	substituted   Type         // Cached result of substitution (computed lazily)
}

func (i *InstantiatedType) String() string {
	argStrings := make([]string, len(i.TypeArguments))
	for idx, arg := range i.TypeArguments {
		argStrings[idx] = arg.String()
	}
	return fmt.Sprintf("%s<%s>", i.Generic.Name, strings.Join(argStrings, ", "))
}

func (i *InstantiatedType) Equals(other Type) bool {
	return i.equalsIn(other, nil)
}

func (i *InstantiatedType) equalsIn(other Type, s *equalsState) bool {
	if o, ok := other.(*InstantiatedType); ok {
		if !i.Generic.equalsIn(o.Generic, s) || len(i.TypeArguments) != len(o.TypeArguments) {
			return false
		}
		for idx, arg := range i.TypeArguments {
			if !equalsIn(arg, o.TypeArguments[idx], s) {
				return false
			}
		}
		return true
	}
	return false
}

func (i *InstantiatedType) typeNode() {}

// Substitute returns the concrete type by replacing type parameters with type arguments
// This is where the "type-level lambda" application happens
func (i *InstantiatedType) Substitute() Type {
	if i.substituted != nil {
		return i.substituted
	}

	if len(i.TypeArguments) != len(i.Generic.TypeParameters) {
		// This should be caught earlier, but return Any as fallback
		i.substituted = Any
		return i.substituted
	}

	// Build substitution map
	substitutions := make(map[*TypeParameter]Type)
	for idx, param := range i.Generic.TypeParameters {
		substitutions[param] = i.TypeArguments[idx]
	}

	// Substitute in the body
	if body, ok := i.Generic.Body.(*ObjectType); ok && body.HoldsThisUnbound() {
		i.substituted = i.substituteInterfaceBody(body, substitutions)
		return i.substituted
	}
	i.substituted = substituteType(i.Generic.Body, substitutions)
	if obj, ok := i.substituted.(*ObjectType); ok && obj.Instantiates == nil && obj != i.Generic.Body &&
		obj.GenericName == i.Generic.Name && len(obj.GenericArgs) == len(i.TypeArguments) {
		// An instance knows its generic, so two of one are related, and
		// inferred from, argument by argument.
		obj.Instantiates = i.Generic
	}
	return i.substituted
}

// substituteType performs type parameter substitution in a type
func substituteType(t Type, substitutions map[*TypeParameter]Type) Type {
	return substituteTypeMemo(t, substitutions, make(map[*ObjectType]*ObjectType))
}

// substituteMembersMemo fills in newObj's members: t's, substituted.
func substituteMembersMemo(t, newObj *ObjectType, substitutions map[*TypeParameter]Type, memo map[*ObjectType]*ObjectType) {
	newObj.Properties = make(map[string]Type, len(t.Props()))
	newObj.OptionalProperties = make(map[string]bool, len(t.OptionalProps()))
	for _, name := range t.PropertyNames() {
		newObj.SetProperty(name, substituteTypeMemo(t.Props()[name], substitutions, memo))
	}
	maps.Copy(newObj.OptionalProperties, t.OptionalProps())
	newObj.StringKeys = t.StringKeyNames()
	if len(t.ReadOnlyProps()) > 0 {
		newObj.ReadOnlyProperties = maps.Clone(t.ReadOnlyProps())
	}
	t.CopyWriteTypes(newObj, func(w Type) Type { return substituteTypeMemo(w, substitutions, memo) })
	if len(t.Bases()) > 0 {
		newObj.BaseTypes = make([]Type, len(t.Bases()))
		for i, base := range t.Bases() {
			newObj.BaseTypes[i] = substituteTypeMemo(base, substitutions, memo)
		}
	}
	for _, sig := range t.CallSigs() {
		newObj.CallSignatures = append(newObj.CallSignatures, substituteMemberSignature(sig, substitutions, memo))
	}
	for _, sig := range t.ConstructSigs() {
		newObj.ConstructSignatures = append(newObj.ConstructSignatures, substituteMemberSignature(sig, substitutions, memo))
	}
	for _, indexSig := range t.IndexSigs() {
		newObj.IndexSignatures = append(newObj.IndexSignatures, &IndexSignature{
			ParamName:  indexSig.ParamName,
			KeyType:    substituteTypeMemo(indexSig.KeyType, substitutions, memo),
			ValueType:  substituteTypeMemo(indexSig.ValueType, substitutions, memo),
			Readonly:   indexSig.Readonly,
			Synthetic:  indexSig.Synthetic,
			SymbolName: indexSig.SymbolName,
			Permissive: indexSig.Permissive,
		})
	}
}

// substituteTypeMemo is substituteType with a table of the object types
// already being copied, so a type that refers back to itself (a class whose
// method returns the class) terminates by reusing the copy under construction.
func substituteTypeMemo(t Type, substitutions map[*TypeParameter]Type, memo map[*ObjectType]*ObjectType) Type {
	if t == nil {
		return nil
	}

	// Types that mention none of the substituted parameters are returned as
	// they are, so identity (and class metadata) survives.
	if !mentionsSubstituted(t, substitutions, memo) {
		return t
	}

	switch t := t.(type) {
	case *TypeParameterType:
		// Replace type parameter with concrete type
		if replacement, ok := substitutions[t.Parameter]; ok {
			return replacement
		}
		return t // Not found, return unchanged

	case *ArrayType:
		// Recursively substitute in element type
		newElementType := substituteTypeMemo(t.ElementType, substitutions, memo)
		return &ArrayType{ElementType: newElementType}

	case *ObjectType:
		// Deep copy and substitute in properties
		if done, ok := memo[t]; ok && done != mentionsMarker {
			return done
		}
		if t.Pending {
			// Filled in later, in place: no copy.
			return t
		}
		if _, bindsThis := substitutions[PolymorphicThis]; bindsThis && t.IsClassInstance() {
			// The `this` in a class's members is its own; one bound here
			// can only be in its type arguments.
			memo[t] = t
			if t.Instantiates == nil || len(t.GenericArgs) != len(t.Instantiates.TypeParameters) {
				return t
			}
			args := make([]Type, len(t.GenericArgs))
			for i, a := range t.GenericArgs {
				args[i] = substituteTypeMemo(a, substitutions, memo)
			}
			inst, ok := NewInstantiatedType(t.Instantiates, args).Substitute().(*ObjectType)
			if !ok {
				return t
			}
			memo[t] = inst
			return inst
		}
		newObj := NewObjectType()
		newObj.PropertyDocs = t.PropertyDocs
		newObj.Doc = t.Doc
		t.CopyDisplay(newObj, func(a Type) Type { return substituteTypeMemo(a, substitutions, memo) })
		memo[t] = newObj
		newObj.ClassMeta = t.ClassMeta
		newObj.IsInterface = t.IsInterface
		newObj.Instantiates = t.Instantiates
		if source, inner, lazy := t.LazySource(); lazy {
			// t's own members are still to be filled in, so the copy's are
			// too: reading them here would go on without end through generics
			// that refer to each other (Foo<T> takes a Bar<T>, Bar<T> a Foo<T>).
			composed := make(map[string]Type, len(inner)+len(substitutions))
			for p, arg := range substitutions {
				composed[p.Name] = arg
			}
			for name, arg := range inner {
				composed[name] = substituteTypeMemo(arg, substitutions, memo)
			}
			later := maps.Clone(substitutions)
			newObj.SetLazyMembers(source, composed, func(filled *ObjectType) {
				substituteMembersMemo(t, filled, later, memo)
			})
			return newObj
		}
		substituteMembersMemo(t, newObj, substitutions, memo)
		return newObj

	case *UnionType:
		// Substitute in all constituent types
		newTypes := make([]Type, len(t.Types))
		for i, constituent := range t.Types {
			newTypes[i] = substituteTypeMemo(constituent, substitutions, memo)
		}
		return NewUnionType(newTypes...)

	case *IntersectionType:
		// Substitute in all constituent types
		newTypes := make([]Type, len(t.Types))
		for i, constituent := range t.Types {
			newTypes[i] = substituteTypeMemo(constituent, substitutions, memo)
		}
		return NewIntersectionType(newTypes...)

	case *InstantiatedType:
		// Recursively substitute in type arguments
		newArgs := make([]Type, len(t.TypeArguments))
		for i, arg := range t.TypeArguments {
			newArgs[i] = substituteTypeMemo(arg, substitutions, memo)
		}
		// Return the InstantiatedType with substituted arguments
		// Don't call Substitute() here to avoid infinite recursion with self-referential types
		return NewInstantiatedType(t.Generic, newArgs)

	case *ReadonlyType:
		// Substitute in the inner type
		newInnerType := substituteTypeMemo(t.InnerType, substitutions, memo)
		return NewReadonlyType(newInnerType)

	// Type operators are substituted structurally; the checker evaluates them
	// where they are used (a call returning zod's objectOutputType<Shape>
	// left Shape inside its mapped and conditional parts).
	case *TupleType:
		if t.Variadic != nil {
			return t.MapVariadic(func(e Type) Type { return substituteTypeMemo(e, substitutions, memo) }, resolveNoSpread)
		}
		elems := make([]Type, len(t.ElementTypes))
		for i, e := range t.ElementTypes {
			elems[i] = substituteTypeMemo(e, substitutions, memo)
		}
		return &TupleType{
			ElementTypes: elems, OptionalElements: t.OptionalElements,
			RestElementType: substituteTypeMemo(t.RestElementType, substitutions, memo),
			Trailing:        MapTypes(t.Trailing, func(e Type) Type { return substituteTypeMemo(e, substitutions, memo) }),
		}
	case *MappedType:
		cp := *t
		cp.ConstraintType = substituteTypeMemo(t.ConstraintType, substitutions, memo)
		cp.ValueType = substituteTypeMemo(t.ValueType, substitutions, memo)
		cp.NameType = substituteTypeMemo(t.NameType, substitutions, memo)
		return &cp
	case *ConditionalType:
		return &ConditionalType{
			CheckType:   substituteTypeMemo(t.CheckType, substitutions, memo),
			ExtendsType: substituteTypeMemo(t.ExtendsType, substitutions, memo),
			TrueType:    substituteTypeMemo(t.TrueType, substitutions, memo),
			FalseType:   substituteTypeMemo(t.FalseType, substitutions, memo),
			Distributed: t.substituteDistribution(substitutions, memo),
		}
	case *IndexedAccessType:
		return &IndexedAccessType{
			ObjectType: substituteTypeMemo(t.ObjectType, substitutions, memo),
			IndexType:  substituteTypeMemo(t.IndexType, substitutions, memo),
		}
	case *KeyofType:
		return &KeyofType{OperandType: substituteTypeMemo(t.OperandType, substitutions, memo)}
	case *GenericTypeAliasForwardReference:
		args := make([]Type, len(t.TypeArguments))
		for i, a := range t.TypeArguments {
			args[i] = substituteTypeMemo(a, substitutions, memo)
		}
		return &GenericTypeAliasForwardReference{AliasName: t.AliasName, TypeArguments: args, Scope: t.Scope}
	case *GenericType:
		// Substitute the outer parameters inside a generic method's body; its
		// own type parameters stay generic.
		params, substitutions, memo := withOwnDefaults(t.TypeParameters, substitutions, memo)
		return &GenericType{Name: t.Name, TypeParameters: params, Body: substituteTypeMemo(t.Body, substitutions, memo)}
	case *TemplateLiteralType:
		parts := make([]TemplateLiteralPart, len(t.Parts))
		for i, part := range t.Parts {
			parts[i] = part
			if !part.IsLiteral {
				parts[i].Type = substituteTypeMemo(part.Type, substitutions, memo)
			}
		}
		return &TemplateLiteralType{Parts: parts}

	// For primitive types and other types that don't contain type parameters
	default:
		return t
	}
}

// withOwnDefaults is params, a generic method's own type parameters, with the
// outer ones substituted in their defaults: then<TResult1 = T> of a
// Promise<string> is then<TResult1 = string>. Such a parameter is a fresh
// copy, which the substitution returned puts in the method's body.
func withOwnDefaults(params []*TypeParameter, substitutions map[*TypeParameter]Type, memo map[*ObjectType]*ObjectType) ([]*TypeParameter, map[*TypeParameter]Type, map[*ObjectType]*ObjectType) {
	own := params
	for i, tp := range params {
		if tp == nil || tp.Default == nil || !mentionsTypeParameter(tp.Default, substitutions, make(map[Type]bool)) {
			continue
		}
		fresh := *tp
		fresh.Default = substituteTypeMemo(tp.Default, substitutions, memo)
		if &own[0] == &params[0] {
			own = slices.Clone(params)
			substitutions = maps.Clone(substitutions)
			memo = make(map[*ObjectType]*ObjectType)
		}
		own[i] = &fresh
		substitutions[tp] = &TypeParameterType{Parameter: &fresh}
	}
	return own, substitutions, memo
}

// Helper functions for creating generic types

// NewTypeParameter creates a new type parameter
func NewTypeParameter(name string, index int, constraint Type) *TypeParameter {
	return &TypeParameter{
		Name:       name,
		Constraint: constraint,
		Index:      index,
	}
}

// NewGenericType creates a new generic type definition
func NewGenericType(name string, typeParams []*TypeParameter, body Type) *GenericType {
	return &GenericType{
		Name:           name,
		TypeParameters: typeParams,
		Body:           body,
	}
}

// NewInstantiatedType creates a new instantiated generic type
func NewInstantiatedType(generic *GenericType, typeArgs []Type) *InstantiatedType {
	return &InstantiatedType{
		Generic:       generic,
		TypeArguments: typeArgs,
	}
}

// InstantiateAlias is the generic type alias g with typeArgs. An alias is
// transparent: unlike an interface's or a class's, its instance is the body
// itself, not a reference to it, so that a value of it narrows and has its
// members wherever it came from. The typings of the built-ins must not hold an
// InstantiatedType of an alias.
func InstantiateAlias(g *GenericType, typeArgs ...Type) Type {
	return NewInstantiatedType(g, typeArgs).Substitute()
}

// Built-in generic types (these replace our hardcoded approach)

var (
	// Array<T> generic type
	ArrayGeneric *GenericType

	// Promise<T> generic type
	PromiseGeneric *GenericType

	// PromiseLike<T>, lib.es5's thenable interface
	PromiseLikeGeneric *GenericType

	// ThisType<T>, lib.es5's empty marker interface: T is the type of `this`
	// in the methods of an object literal contextually typed by it
	ThisTypeGeneric *GenericType

	// Generator<T, TReturn, TNext> generic type
	GeneratorGeneric *GenericType

	// AsyncGenerator<T, TReturn, TNext> generic type
	AsyncGeneratorGeneric *GenericType
)

func init() {
	// Create Array<T> generic type
	arrayT := NewTypeParameter("T", 0, nil)
	arrayBody := &ArrayType{ElementType: &TypeParameterType{Parameter: arrayT}}
	ArrayGeneric = NewGenericType("Array", []*TypeParameter{arrayT}, arrayBody)

	thisT := NewTypeParameter("T", 0, nil)
	thisBody := NewObjectType()
	thisBody.GenericName = "ThisType"
	thisBody.GenericArgs = []Type{&TypeParameterType{Parameter: thisT}}
	ThisTypeGeneric = NewGenericType("ThisType", []*TypeParameter{thisT}, thisBody)

	// Create Promise<T> generic type
	promiseT := NewTypeParameter("T", 0, nil)
	promiseTType := &TypeParameterType{Parameter: promiseT}

	orNullish := func(t Type) Type { return NewUnionType(t, Undefined, Null) }
	// interface PromiseLike<T> {
	//   then<TResult1 = T, TResult2 = never>(
	//     onfulfilled?: ((value: T) => TResult1 | PromiseLike<TResult1>) | undefined | null,
	//     onrejected?: ((reason: any) => TResult2 | PromiseLike<TResult2>) | undefined | null,
	//   ): PromiseLike<TResult1 | TResult2>;
	// }
	likeT := NewTypeParameter("T", 0, nil)
	likeTType := &TypeParameterType{Parameter: likeT}
	likeGeneric := &GenericType{Name: "PromiseLike", TypeParameters: []*TypeParameter{likeT}}
	likeOf := func(t Type) Type { return NewInstantiatedType(likeGeneric, []Type{t}) }
	likeResult1 := &TypeParameter{Name: "TResult1", Default: likeTType, Index: 0}
	likeResult2 := &TypeParameter{Name: "TResult2", Default: Never, Index: 1}
	lr1, lr2 := &TypeParameterType{Parameter: likeResult1}, &TypeParameterType{Parameter: likeResult2}
	likeFulfilled := NewFunctionType(&Signature{ParameterNames: []string{"value"}, ParameterTypes: []Type{likeTType}, ReturnType: NewUnionType(lr1, likeOf(lr1))})
	likeRejected := NewFunctionType(&Signature{ParameterNames: []string{"reason"}, ParameterTypes: []Type{Any}, ReturnType: NewUnionType(lr2, likeOf(lr2))})
	likeBody := NewObjectType()
	likeBody.IsInterface = true
	likeBody.WithProperty("then", &GenericType{
		Name:           "then",
		TypeParameters: []*TypeParameter{likeResult1, likeResult2},
		Body: NewFunctionType(&Signature{
			ParameterNames: []string{"onfulfilled", "onrejected"},
			ParameterTypes: []Type{orNullish(likeFulfilled), orNullish(likeRejected)},
			OptionalParams: []bool{true, true},
			ReturnType:     likeOf(NewUnionType(lr1, lr2)),
		}),
	})
	likeBody.GenericName = "PromiseLike"
	likeBody.GenericArgs = []Type{likeTType}
	likeGeneric.Body = likeBody
	// FIXME: an object literal implementing then by hand (`{ then(ok) {...} }`)
	// does not relate to the generic then, which tsc accepts.
	PromiseLikeGeneric = likeGeneric

	// Promise<T>'s methods as lib.es5 declares them. The body names
	// Promise itself, so the generic is made first and filled in after.
	promiseGeneric := &GenericType{Name: "Promise", TypeParameters: []*TypeParameter{promiseT}}
	promiseOf := func(t Type) Type { return NewInstantiatedType(promiseGeneric, []Type{t}) }
	awaitable := func(t Type) Type { return NewUnionType(t, likeOf(t)) }
	promiseBody := NewObjectType()

	// then<TResult1 = T, TResult2 = never>(
	//   onfulfilled?: ((value: T) => TResult1 | PromiseLike<TResult1>) | undefined | null,
	//   onrejected?: ((reason: any) => TResult2 | PromiseLike<TResult2>) | undefined | null,
	// ): Promise<TResult1 | TResult2>
	tResult1 := &TypeParameter{Name: "TResult1", Default: promiseTType, Index: 0}
	tResult2 := &TypeParameter{Name: "TResult2", Default: Never, Index: 1}
	r1, r2 := &TypeParameterType{Parameter: tResult1}, &TypeParameterType{Parameter: tResult2}
	onFulfilled := NewFunctionType(&Signature{ParameterNames: []string{"value"}, ParameterTypes: []Type{promiseTType}, ReturnType: awaitable(r1)})
	onRejected := NewFunctionType(&Signature{ParameterNames: []string{"reason"}, ParameterTypes: []Type{Any}, ReturnType: awaitable(r2)})
	promiseBody.WithProperty("then", &GenericType{
		Name:           "then",
		TypeParameters: []*TypeParameter{tResult1, tResult2},
		Body: NewFunctionType(&Signature{
			ParameterNames: []string{"onfulfilled", "onrejected"},
			ParameterTypes: []Type{orNullish(onFulfilled), orNullish(onRejected)},
			OptionalParams: []bool{true, true},
			ReturnType:     promiseOf(NewUnionType(r1, r2)),
		}),
	})

	// catch<TResult = never>(
	//   onrejected?: ((reason: any) => TResult | PromiseLike<TResult>) | undefined | null,
	// ): Promise<T | TResult>
	tResult := &TypeParameter{Name: "TResult", Default: Never, Index: 0}
	r := &TypeParameterType{Parameter: tResult}
	onCatch := NewFunctionType(&Signature{ParameterNames: []string{"reason"}, ParameterTypes: []Type{Any}, ReturnType: awaitable(r)})
	promiseBody.WithProperty("catch", &GenericType{
		Name:           "catch",
		TypeParameters: []*TypeParameter{tResult},
		Body: NewFunctionType(&Signature{
			ParameterNames: []string{"onrejected"},
			ParameterTypes: []Type{orNullish(onCatch)},
			OptionalParams: []bool{true},
			ReturnType:     promiseOf(NewUnionType(promiseTType, r)),
		}),
	})

	// finally(onfinally?: (() => void) | undefined | null): Promise<T>
	onFinally := NewFunctionType(&Signature{ReturnType: Void})
	promiseBody.WithProperty("finally", NewFunctionType(&Signature{
		ParameterNames: []string{"onfinally"},
		ParameterTypes: []Type{orNullish(onFinally)},
		OptionalParams: []bool{true},
		ReturnType:     promiseOf(promiseTType),
	}))

	// Its instances print, and relate by arguments, as Promise<X>.
	promiseBody.GenericName = "Promise"
	promiseBody.GenericArgs = []Type{promiseTType}
	promiseGeneric.Body = promiseBody
	PromiseGeneric = promiseGeneric

	// Create Generator<T, TReturn, TNext> generic type
	t := NewTypeParameter("T", 0, nil)
	tReturn := NewTypeParameter("TReturn", 1, nil)
	tNext := NewTypeParameter("TNext", 2, nil)

	// Create types for the parameters
	tType := &TypeParameterType{Parameter: t}
	tReturnType := &TypeParameterType{Parameter: tReturn}
	tNextType := &TypeParameterType{Parameter: tNext}

	iteratorResultType := IteratorResultOf(tType, tReturnType)

	// Generator<T, TReturn, TNext> extends IteratorObject: it is its own
	// iterator, [Symbol.iterator](): Generator<T, TReturn, TNext>.
	t.Default, tReturn.Default, tNext.Default = Unknown, Any, Any
	GeneratorGeneric = &GenericType{Name: "Generator", TypeParameters: []*TypeParameter{t, tReturn, tNext}}
	generatorBody := NewObjectType().
		// next(value?: TNext): IteratorResult<T, TReturn>
		WithProperty("next", NewOptionalFunction(
			[]Type{tNextType},
			iteratorResultType,
			[]bool{true})).
		// return(value?: any): IteratorResult<T, TReturn>
		// Note: .return() accepts any value, not just TReturn
		WithProperty("return", NewOptionalFunction(
			[]Type{Any},
			iteratorResultType,
			[]bool{true})).
		// throw(exception?: any): IteratorResult<T, TReturn>
		WithProperty("throw", NewOptionalFunction(
			[]Type{Any},
			iteratorResultType,
			[]bool{true})).
		WithProperty("__COMPUTED_PROPERTY__", NewSimpleFunction(nil,
			NewInstantiatedType(GeneratorGeneric, []Type{tType, tReturnType, tNextType})))
	addIteratorHelpers(generatorBody, tType, IteratorObjectGeneric)
	generatorBody.GenericName = "Generator"
	generatorBody.GenericArgs = []Type{tType, tReturnType, tNextType}
	GeneratorGeneric.Body = generatorBody

	// Create AsyncGenerator<T, TReturn, TNext> generic type
	tAsync := NewTypeParameter("T", 0, nil)
	tReturnAsync := NewTypeParameter("TReturn", 1, nil)
	tNextAsync := NewTypeParameter("TNext", 2, nil)

	tTypeAsync := &TypeParameterType{Parameter: tAsync}
	tReturnTypeAsync := &TypeParameterType{Parameter: tReturnAsync}
	tNextTypeAsync := &TypeParameterType{Parameter: tNextAsync}

	// AsyncGenerator's methods return Promise<IteratorResult<T, TReturn>>.
	promiseIteratorResult := NewInstantiatedType(PromiseGeneric, []Type{IteratorResultOf(tTypeAsync, tReturnTypeAsync)})
	AsyncGeneratorGeneric = &GenericType{Name: "AsyncGenerator", TypeParameters: []*TypeParameter{tAsync, tReturnAsync, tNextAsync}}

	// Create async generator body with iterator protocol methods that return promises
	asyncGeneratorBody := NewObjectType().
		// next(value?: TNext): Promise<IteratorResult<T, TReturn>>
		WithProperty("next", NewOptionalFunction(
			[]Type{tNextTypeAsync},
			promiseIteratorResult,
			[]bool{true})).
		// return(value?: any): Promise<IteratorResult<T, TReturn>>
		// Note: .return() accepts any value, not just TReturn
		WithProperty("return", NewOptionalFunction(
			[]Type{Any},
			promiseIteratorResult,
			[]bool{true})).
		// throw(exception?: any): Promise<IteratorResult<T, TReturn>>
		WithProperty("throw", NewOptionalFunction(
			[]Type{Any},
			promiseIteratorResult,
			[]bool{true})).
		// [Symbol.asyncIterator](): AsyncGenerator<T, TReturn, TNext>
		WithProperty("@@symbol:asyncIterator", NewSimpleFunction(nil,
			NewInstantiatedType(AsyncGeneratorGeneric, []Type{tTypeAsync, tReturnTypeAsync, tNextTypeAsync})))

	tAsync.Default, tReturnAsync.Default, tNextAsync.Default = Unknown, Any, Any
	asyncGeneratorBody.GenericName = "AsyncGenerator"
	asyncGeneratorBody.GenericArgs = []Type{tTypeAsync, tReturnTypeAsync, tNextTypeAsync}
	AsyncGeneratorGeneric.Body = asyncGeneratorBody
}

// substituteSignature performs type parameter substitution in a signature
func substituteSignature(sig *Signature, substitutions map[*TypeParameter]Type) *Signature {
	return substituteSignatureMemo(sig, substitutions, make(map[*ObjectType]*ObjectType))
}

// substituteMemberSignature substitutes in a signature that is a member of an
// object type. The signature's own type parameters shadow any substituted
// parameter of the same identity, so they are left alone.
func substituteMemberSignature(sig *Signature, substitutions map[*TypeParameter]Type, memo map[*ObjectType]*ObjectType) *Signature {
	if sig != nil && len(sig.TypeParameters) > 0 {
		shadowed := false
		for _, tp := range sig.TypeParameters {
			if _, ok := substitutions[tp]; ok {
				shadowed = true
				break
			}
		}
		if shadowed {
			inner := make(map[*TypeParameter]Type, len(substitutions))
			for k, v := range substitutions {
				inner[k] = v
			}
			for _, tp := range sig.TypeParameters {
				delete(inner, tp)
			}
			memo := make(map[*ObjectType]*ObjectType)
			out := substituteSignatureMemo(sig, inner, memo)
			out.TypeParameters = sig.TypeParameters
			out.OuterSubstitution = outerSubstitution(sig, inner, memo)
			return out
		}
	}
	out := substituteSignatureMemo(sig, substitutions, memo)
	if out != nil {
		out.TypeParameters = sig.TypeParameters
		out.OuterSubstitution = outerSubstitution(sig, substitutions, memo)
	}
	return out
}

// outerSubstitution is the OuterSubstitution of sig once substitutions
// instantiate the type it is a member of: what they, and those before them,
// replace in the constraints and defaults of sig's own type parameters.
func outerSubstitution(sig *Signature, substitutions map[*TypeParameter]Type, memo map[*ObjectType]*ObjectType) map[string]Type {
	mentioned := slices.ContainsFunc(sig.TypeParameters, func(tp *TypeParameter) bool {
		return tp != nil && (tp.Constraint != nil && mentionsTypeParameter(tp.Constraint, substitutions, make(map[Type]bool)) ||
			tp.Default != nil && mentionsTypeParameter(tp.Default, substitutions, make(map[Type]bool)))
	})
	if len(sig.OuterSubstitution) == 0 && !mentioned {
		return nil
	}
	outer := make(map[string]Type, len(sig.OuterSubstitution)+len(substitutions))
	for p, t := range substitutions {
		outer[p.Name] = t
	}
	for name, t := range sig.OuterSubstitution {
		outer[name] = substituteTypeMemo(t, substitutions, memo)
	}
	return outer
}

func substituteSignatureMemo(sig *Signature, substitutions map[*TypeParameter]Type, memo map[*ObjectType]*ObjectType) *Signature {
	if sig == nil {
		return nil
	}

	// Substitute parameter types
	newParamTypes := make([]Type, len(sig.ParameterTypes))
	for i, paramType := range sig.ParameterTypes {
		newParamTypes[i] = substituteTypeMemo(paramType, substitutions, memo)
	}

	// Substitute return type
	newReturnType := substituteTypeMemo(sig.ReturnType, substitutions, memo)

	// Substitute rest parameter type if present
	var newRestParamType Type
	if sig.RestParameterType != nil {
		newRestParamType = substituteTypeMemo(sig.RestParameterType, substitutions, memo)
	}

	// The `this` parameter is part of the signature: dropping it would
	// leave an instantiated callback type without its contextual this.
	var newThisType Type
	if sig.ThisType != nil {
		newThisType = substituteTypeMemo(sig.ThisType, substitutions, memo)
	}

	return &Signature{
		ParameterTypes:    newParamTypes,
		ReturnType:        newReturnType,
		OptionalParams:    sig.OptionalParams, // Copy as-is
		IsVariadic:        sig.IsVariadic,
		StrictVariance:    sig.StrictVariance,
		ParamOfTypeParam:  sig.NoteReplacedParams(newParamTypes),
		IsMethodDecl:      sig.IsMethodDecl,
		RestParameterType: newRestParamType,
		ThisType:          newThisType,
	}
}

// mentionsMarker is memo's entry for an object type a substitution has found
// to mention one of its parameters but has not copied yet.
var mentionsMarker = &ObjectType{}

// mentionsSubstituted is mentionsTypeParameter for one substitution, with
// every object type's answer remembered in memo: an object the substitution
// leaves as it is maps to itself, one it will copy to mentionsMarker (or to
// its copy). Objects on a cycle are settled together, as Tarjan's algorithm
// settles a strongly connected component, so substituting into each member of
// a large graph does not walk the graph again.
func mentionsSubstituted(t Type, substitutions map[*TypeParameter]Type, memo map[*ObjectType]*ObjectType) bool {
	if o, ok := t.(*ObjectType); ok {
		if done, ok := memo[o]; ok {
			return done != o
		}
	}
	w := &mentionWalker{params: substitutions, memo: memo, exact: true, index: map[*ObjectType]int{}, onStack: map[*ObjectType]bool{}}
	if w.mentions(t) {
		// What is left on the stack reaches an object on the path to the
		// mention, so it mentions a parameter too.
		for _, o := range w.stack {
			if !o.Pending {
				if _, ok := memo[o]; !ok {
					memo[o] = mentionsMarker
				}
			}
		}
		return true
	}
	return false
}

// mentionsTypeParameter reports whether t refers to any of the given type
// parameters (visited guards against self-referential types).
func mentionsTypeParameter(t Type, params map[*TypeParameter]Type, visited map[Type]bool) bool {
	w := &mentionWalker{params: params, visited: visited}
	return w.mentions(t)
}

// mentionWalker walks a type for mentions of params. With
// memo set it is mentionsSubstituted's walk, and object types are tracked
// with Tarjan's index, low link and stack; otherwise visited
// guards against cycles.
type mentionWalker struct {
	params  map[*TypeParameter]Type
	visited map[Type]bool
	// exact asks what substituteTypeMemo would change, rather than what might
	// depend on params once resolved.
	exact bool

	memo    map[*ObjectType]*ObjectType
	index   map[*ObjectType]int
	onStack map[*ObjectType]bool
	stack   []*ObjectType
	low     int
}

func (w *mentionWalker) mentions(t Type) bool {
	if t == nil {
		return false
	}
	switch tt := t.(type) {
	case *TypeParameterType:
		_, ok := w.params[tt.Parameter]
		return ok
	case *ArrayType:
		return w.mentions(tt.ElementType)
	case *ReadonlyType:
		return w.mentions(tt.InnerType)
	case *UnionType:
		for _, m := range tt.Types {
			if w.mentions(m) {
				return true
			}
		}
	case *IntersectionType:
		for _, m := range tt.Types {
			if w.mentions(m) {
				return true
			}
		}
	case *InstantiatedType:
		for _, a := range tt.TypeArguments {
			if w.mentions(a) {
				return true
			}
		}
	case *ObjectType:
		if w.memo != nil {
			return w.objectInComponent(tt)
		}
		if w.visited[t] {
			return false
		}
		w.visited[t] = true
		return w.objectMembers(tt)
	case *TupleType:
		for _, e := range tt.Variadic {
			if w.mentions(e.Type) {
				return true
			}
		}
		for _, e := range tt.ElementTypes {
			if w.mentions(e) {
				return true
			}
		}
		for _, e := range tt.Trailing {
			if w.mentions(e) {
				return true
			}
		}
		return w.mentions(tt.RestElementType)
	case *MappedType:
		return w.mentions(tt.ConstraintType) || w.mentions(tt.ValueType) || w.mentions(tt.NameType)
	case *ConditionalType:
		return w.mentions(tt.CheckType) || w.mentions(tt.ExtendsType) || w.mentions(tt.TrueType) || w.mentions(tt.FalseType)
	case *IndexedAccessType:
		return w.mentions(tt.ObjectType) || w.mentions(tt.IndexType)
	case *KeyofType:
		return w.mentions(tt.OperandType)
	case *GenericType:
		// A generic method of a generic interface (Iterator<T>.map<U>)
		// mentions the outer parameters in its body.
		return w.mentions(tt.Body)
	case *GenericTypeAliasForwardReference:
		for _, a := range tt.TypeArguments {
			if w.mentions(a) {
				return true
			}
		}
	case *TemplateLiteralType:
		for _, part := range tt.Parts {
			if !part.IsLiteral && w.mentions(part.Type) {
				return true
			}
		}
	default:
		if w.exact {
			return false // a kind substituteTypeMemo leaves as it is
		}
		// Other types are conservatively treated as possibly mentioning the
		// parameters.
		switch tt := t.(type) {
		case *Primitive, *LiteralType, *EnumMemberType, *EnumType, *TypeofType:
			return false
		case *TypeAliasForwardReference, *ForwardReferenceType:
			// The name of a type without type arguments: a declaration that a
			// signature's or type's own parameters are not in scope of.
			return false
		case *InferType:
			return w.mentions(tt.Extends) || w.mentions(tt.Constraint)
		case *TypePredicateType:
			return w.mentions(tt.Type)
		case *StringMappingType:
			return w.mentions(tt.Type)
		case *ParameterizedForwardReferenceType:
			return slices.ContainsFunc(tt.TypeArguments, w.mentions)
		}
		return true
	}
	return false
}

// objectInComponent is the object step of mentionsSubstituted's walk. An
// object whose walk finds no mention and reaches nothing still open below its
// own index closes a component: all of it is recorded in memo as mentioning
// nothing. A mention ends the whole walk, and mentionsSubstituted records what
// is still on the stack.
func (w *mentionWalker) objectInComponent(o *ObjectType) bool {
	if done, ok := w.memo[o]; ok {
		return done != o
	}
	if i, ok := w.index[o]; ok {
		if w.onStack[o] && i < w.low {
			w.low = i
		}
		return false
	}
	i := len(w.index)
	w.index[o] = i
	w.onStack[o] = true
	w.stack = append(w.stack, o)
	outer := w.low
	w.low = i
	if w.objectMembers(o) {
		return true
	}
	low := w.low
	if low < outer {
		w.low = low
	} else {
		w.low = outer
	}
	if low == i {
		for {
			top := w.stack[len(w.stack)-1]
			w.stack = w.stack[:len(w.stack)-1]
			w.onStack[top] = false
			if !top.Pending {
				w.memo[top] = top
			}
			if top == o {
				break
			}
		}
	}
	return false
}

// lazyMembers is objectMembers for an object whose members are not filled in
// yet: they will be source's with substitution applied, so a parameter comes
// from what the substitution puts in, or from source unless the substitution
// replaces it. Filling them in to look would make the next lazy object, on and
// on through generics that refer to each other.
func (w *mentionWalker) lazyMembers(tt, source *ObjectType, substitution map[string]Type) bool {
	for _, a := range tt.GenericArgs {
		if w.mentions(a) {
			return true
		}
	}
	for _, name := range SortedPropertyNames(substitution) {
		if w.mentions(substitution[name]) {
			return true
		}
	}
	left := make(map[*TypeParameter]Type, len(w.params))
	for p, t := range w.params {
		if _, replaced := substitution[p.Name]; !replaced {
			left[p] = t
		}
	}
	switch len(left) {
	case 0:
		return false
	case len(w.params):
		return w.mentions(source)
	}
	inner := &mentionWalker{params: left, visited: map[Type]bool{}, exact: w.exact}
	return inner.mentions(source)
}

// declaredBy reports whether every parameter looked for is one sig declares
// itself: within sig they are its own, not the ones being replaced.
func (w *mentionWalker) declaredBy(sig *Signature) bool {
	if len(sig.TypeParameters) < len(w.params) {
		return false
	}
	own := 0
	for _, tp := range sig.TypeParameters {
		if _, ok := w.params[tp]; ok {
			own++
		}
	}
	return own > 0 && own == len(w.params)
}

func (w *mentionWalker) objectMembers(tt *ObjectType) bool {
	if _, this := w.params[PolymorphicThis]; this && tt.OwnsThis() {
		// The `this` in its members is its own.
		for _, a := range tt.GenericArgs {
			if w.mentions(a) {
				return true
			}
		}
		if len(w.params) == 1 || tt.IsClassInstance() {
			return false
		}
	}
	if tt.OnlyArgumentsMention() {
		for _, a := range tt.GenericArgs {
			if w.mentions(a) {
				return true
			}
		}
		return false
	}
	if source, substitution, lazy := tt.LazySource(); lazy {
		return w.lazyMembers(tt, source, substitution)
	}
	for _, p := range tt.Props() {
		if w.mentions(p) {
			return true
		}
	}
	for _, sigs := range [][]*Signature{tt.CallSigs(), tt.ConstructSigs()} {
		for _, sig := range sigs {
			if w.declaredBy(sig) {
				continue
			}
			for _, p := range sig.ParameterTypes {
				if w.mentions(p) {
					return true
				}
			}
			if w.mentions(sig.ReturnType) || w.mentions(sig.RestParameterType) || w.mentions(sig.ThisType) {
				return true
			}
			for _, tp := range sig.TypeParameters {
				if tp != nil && (w.mentions(tp.Constraint) || w.mentions(tp.Default)) {
					return true
				}
			}
		}
	}
	for _, idx := range tt.IndexSigs() {
		if w.mentions(idx.KeyType) || w.mentions(idx.ValueType) || w.mentions(idx.ConstraintType) {
			return true
		}
	}
	for _, base := range tt.Bases() {
		if w.mentions(base) {
			return true
		}
	}
	for _, a := range tt.GenericArgs {
		if w.mentions(a) {
			return true
		}
	}
	return false
}

// PolymorphicThis is the type parameter `this` stands for in the declared type
// of a class's or interface's member (`optional(): ZodOptional<this>`): the
// type of the receiver the member is read from (see ThisMembers).
var PolymorphicThis = &TypeParameter{Name: "this"}

// MentionsTypeParameter reports whether t may refer to p (conservatively:
// type operators it does not walk count as a mention).
func MentionsTypeParameter(t Type, p *TypeParameter) bool {
	return mentionsTypeParameter(t, map[*TypeParameter]Type{p: nil}, map[Type]bool{})
}

// MentionsAnyTypeParameter reports whether t may refer to any parameter in
// params (conservatively, as mentionsTypeParameter).
func MentionsAnyTypeParameter(t Type, params map[*TypeParameter]Type) bool {
	return mentionsTypeParameter(t, params, map[Type]bool{})
}
