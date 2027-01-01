package checker

import (
	"fmt"
	"maps"
	"math/big"
	"slices"
	"sort"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"

	"github.com/nooga/paserati/pkg/errors"
	"github.com/nooga/paserati/pkg/lexer"
	"github.com/nooga/paserati/pkg/parser"
	"github.com/nooga/paserati/pkg/types"
	"github.com/nooga/paserati/pkg/vm"
)

// --- Helper Functions ---

// checkTypeRefDefined walks a type expression and emits TS2304 for any type name
// that is not defined in the current environment. Used for strict contexts like
// generic class/interface constraints where forward references are not allowed.
func (c *Checker) checkTypeRefDefined(node parser.Expression) {
	if node == nil {
		return
	}
	switch n := node.(type) {
	case *parser.Identifier:
		if n.Value == c.typeRefSelfName {
			return
		}
		// Skip built-in primitive names and type parameters
		if _, found := c.env.ResolveTypeParameter(n.Value); found {
			return
		}
		if _, found := c.env.ResolveType(n.Value); found {
			return
		}
		if _, _, found := c.env.Resolve(n.Value); found {
			return
		}
		// Check primitives
		switch n.Value {
		case "string", "number", "boolean", "any", "void", "never", "unknown",
			"null", "undefined", "object", "symbol", "bigint":
			return
		}
		if c.declaredTypeNames[n.Value] {
			return // declared further down (see resolveTypeAnnotation)
		}
		c.addCannotFindTypeNameError(n, c.env, n.Value)
	case *parser.GenericTypeRef:
		// Check the base name. A qualified one (`core.T<X>`) names a member
		// of its namespace, which resolving the reference checks.
		if n.Qualifier == nil {
			c.checkTypeRefDefined(n.Name)
		}
		// Check type arguments recursively
		for _, arg := range n.TypeArguments {
			c.checkTypeRefDefined(arg)
		}
	}
}

// resolveTypeAnnotation converts a parser node representing a type annotation
// into a types.Type representation.
func (c *Checker) resolveTypeAnnotation(node parser.Expression) types.Type {
	t := c.resolveTypeAnnotationNode(node)
	if t != nil {
		t = c.resolveDeferredTypeofIndex(t, false)
	}
	// Parts left deferred by an alias resolved before the classes it mentions
	// are evaluated where the alias is used.
	return c.settleType(t)
}

// aliasPlaceholder is a reference to a type alias of env that is not resolved
// yet, and is looked up there once it is.
func aliasPlaceholder(env *Environment, name string) *types.TypeAliasForwardReference {
	return &types.TypeAliasForwardReference{
		AliasName: name,
		Resolve: func() types.Type {
			t, _ := env.ResolveType(name)
			return t
		},
	}
}

// settleType re-evaluates the parts of t that were deferred because their
// inputs did not exist yet: aliases resolve in Pass 1, before classes are
// filled in, so `ZodNumber["_output"]` met the empty class placeholder and
// `ZodType extends ZodTypeAny ? ...` met no ZodType at all. The placeholders
// are filled in place, so by the time a type is used these compute. It walks
// unions, intersections, indexed accesses, conditionals and forward
// references; object members are settled where they are read.
func (c *Checker) settleType(t types.Type) types.Type {
	return c.settleTypeDepth(t, 0)
}

func (c *Checker) settleTypeDepth(t types.Type, depth int) types.Type {
	if t == nil || depth > 16 {
		return t
	}
	switch tt := t.(type) {
	case *types.IndexedAccessType:
		obj := c.settleTypeDepth(tt.ObjectType, depth+1)
		idx := c.settleTypeDepth(tt.IndexType, depth+1)
		if keyof, ok := idx.(*types.KeyofType); ok && keyof != tt.IndexType && !hasGenericKeyof(keyof, 0) {
			// `Result[keyof FastifySchema['response']]`, where FastifySchema
			// had no members yet when it was written: an index is its keys,
			// not a keyof some mapped type is over.
			if keys := c.computeKeyofType(keyof.OperandType); keys != nil {
				idx = keys
			}
		}
		_, objIsParam := obj.(*types.TypeParameterType)
		_, idxIsParam := idx.(*types.TypeParameterType)
		if !objIsParam && !idxIsParam {
			if resolved := c.computeIndexedAccessType(obj, idx); resolved != nil {
				return c.settleTypeDepth(resolved, depth+1)
			}
		}
		if obj != tt.ObjectType || idx != tt.IndexType {
			return &types.IndexedAccessType{ObjectType: obj, IndexType: idx}
		}
	case *types.ConditionalType:
		if resumed, ok := c.resumeDistribution(tt, func(t types.Type) types.Type { return c.settleTypeDepth(t, depth+1) }); ok {
			return c.settleTypeDepth(resumed, depth+1)
		}
		check := c.settleTypeDepth(tt.CheckType, depth+1)
		ext := c.settleTypeDepth(tt.ExtendsType, depth+1)
		if resolved := c.computeInstantiated(tt, check, ext, tt.TrueType, tt.FalseType); resolved != nil {
			if _, still := resolved.(*types.ConditionalType); !still {
				return c.settleTypeDepth(resolved, depth+1)
			}
		}
	case *types.GenericTypeAliasForwardReference:
		if awaitsInference(tt) {
			return t
		}
		if inst := c.instantiateAliasReference(tt); inst != nil {
			return c.settleTypeDepth(inst, depth+1)
		}
	case *types.ArrayType:
		if holdsReference(tt.ElementType) {
			if elem := c.settleTypeDepth(tt.ElementType, depth+1); elem != tt.ElementType {
				return &types.ArrayType{ElementType: elem}
			}
		}
	case *types.UnionType:
		changed := false
		members := make([]types.Type, len(tt.Types))
		for i, m := range tt.Types {
			members[i] = c.settleTypeDepth(m, depth+1)
			changed = changed || members[i] != m
		}
		if changed {
			return types.NewUnionType(members...)
		}
	case *types.IntersectionType:
		changed := false
		members := make([]types.Type, len(tt.Types))
		for i, m := range tt.Types {
			members[i] = c.settleTypeDepth(m, depth+1)
			changed = changed || members[i] != m
		}
		if changed {
			return types.NewIntersectionType(members...)
		}
	case *types.KeyofType:
		if tof, ok := tt.OperandType.(*types.TypeofType); ok {
			// `keyof typeof C` written before C was declared.
			if r := c.resolveTypeofTypeIfNeeded(tof); r != types.Any {
				if _, still := r.(*types.TypeofType); !still {
					tt.OperandType = r // in place: signatures captured it
					return c.computeKeyofType(r)
				}
			}
			return t
		}
		if obj, ok := tt.OperandType.(*types.ObjectType); ok {
			// Written before obj had all its members.
			if obj.Incomplete() {
				return t
			}
			return c.computeKeyofType(obj)
		}
		// Stays a keyof, so a mapped type over it remains homomorphic.
		if operand := c.settleTypeDepth(tt.OperandType, depth+1); operand != tt.OperandType {
			if depth == 0 && !c.typeContainsTypeParameter(operand) {
				return c.computeKeyofType(operand) // no mapped type is over it
			}
			return &types.KeyofType{OperandType: operand}
		}
	case *types.MappedType:
		// The key set may be a deferred `{ ... }[keyof T]` (zod's requiredKeys).
		if keyof, ok := tt.ConstraintType.(*types.KeyofType); ok {
			if _, isObj := keyof.OperandType.(*types.ObjectType); isObj {
				return t // stays a keyof: the mapped type is homomorphic
			}
		}
		if constraint := c.settleTypeDepth(tt.ConstraintType, depth+1); constraint != tt.ConstraintType {
			cp := *tt
			cp.ConstraintType = constraint
			return &cp
		}
	case *types.ObjectType:
		// Only properties that are themselves deferred are settled, so an
		// ordinary (possibly recursive) class type is returned as is.
		// Settling a member may settle the object again (tailwind's
		// `backdropBlur: ThemeConfig['blur']` inside ThemeConfig): each
		// round settles every member anew, exponentially, so an object is
		// settled once at a time.
		if c.settlingObjects[tt] {
			return t
		}
		if c.settlingObjects == nil {
			c.settlingObjects = map[*types.ObjectType]bool{}
		}
		c.settlingObjects[tt] = true
		defer delete(c.settlingObjects, tt)
		if tt.FilledInPlace() {
			return t
		}
		// An interface or class is settled in place: a copy would not be the
		// one its members' `this` is, nor one another can extend.
		inPlace := tt.IsInterface || tt.IsClassInstance()
		var settled map[string]types.Type
		for _, name := range tt.PropertyNames() {
			prop := tt.Props()[name]
			// Forward references in members (`owner: OwnerList<T>`) resolve
			// where they are read; copying a recursive interface to settle
			// them would lose its identity.
			if !isDeferredComputation(prop) || tt.HoldsThisUnbound() && tt.PropertyMentionsThis(name) {
				continue
			}
			if np := c.settleTypeDepth(prop, depth+1); np != prop {
				if inPlace {
					tt.Props()[name] = np
					continue
				}
				if settled == nil {
					settled = map[string]types.Type{}
				}
				settled[name] = np
			}
		}
		if settled != nil {
			return cloneObjectTypeWithTypes(tt, func(p types.Type) types.Type {
				for name, np := range settled {
					if tt.Props()[name] == p {
						return np
					}
				}
				return p
			})
		}
	}
	return t
}

// reachesPending reports whether a class or interface placeholder not filled
// in yet is reachable from t through members, base types, type arguments or
// union and intersection members (a few levels deep).
func reachesPending(t types.Type, depth int, seen map[types.Type]bool) bool {
	if t == nil || depth > 4 {
		return false
	}
	if seen == nil {
		seen = map[types.Type]bool{}
	}
	if seen[t] {
		return false
	}
	seen[t] = true
	switch tt := t.(type) {
	case *types.TypeParameterType:
		// `this` in an interface's declaration: the members it is known to
		// have are being declared.
		return tt.ThisOf != nil
	case *types.ObjectType:
		if tt.Incomplete() {
			return true
		}
		for _, p := range tt.Props() {
			if reachesPending(p, depth+1, seen) {
				return true
			}
		}
		for _, b := range tt.Bases() {
			if reachesPending(b, depth+1, seen) {
				return true
			}
		}
	case *types.UnionType:
		for _, m := range tt.Types {
			if reachesPending(m, depth+1, seen) {
				return true
			}
		}
	case *types.IntersectionType:
		for _, m := range tt.Types {
			if reachesPending(m, depth+1, seen) {
				return true
			}
		}
	case *types.ArrayType:
		return reachesPending(tt.ElementType, depth+1, seen)
	case *types.KeyofType:
		return reachesPending(tt.OperandType, depth+1, seen)
	}
	return false
}

// awaitsUndeclaredAlias reports whether t is an indexed access whose base
// constraint indexes a generic its module has not declared yet (an import
// cycle still declaring it): TRouter['_def']['_config'] reads
// RootConfig<...>['$types'] until rootConfig.ts declares RootConfig.
func (c *Checker) awaitsUndeclaredAlias(t types.Type) bool {
	if _, ok := t.(*types.IndexedAccessType); !ok {
		return false
	}
	base := c.baseConstraint(t, 0)
	for {
		ia, ok := base.(*types.IndexedAccessType)
		if !ok {
			break
		}
		base = ia.ObjectType
	}
	ref, ok := base.(*types.GenericTypeAliasForwardReference)
	if ok && c.instantiateAliasReference(ref) == nil {
		return true
	}
	// TConfig['EventSource'] whose TConfig extends an interface declared
	// further down: the constraint is a placeholder until then.
	obj := t
	for {
		ia, ok := obj.(*types.IndexedAccessType)
		if !ok {
			break
		}
		obj = ia.ObjectType
	}
	for depth := 0; depth < 8; depth++ {
		tp, ok := obj.(*types.TypeParameterType)
		if !ok || tp.Parameter == nil || tp.Parameter.Constraint == nil {
			break
		}
		obj = tp.Parameter.Constraint
	}
	return reachesPending(obj, 0, nil)
}

// reachesUnresolvedTypeof reports whether t reaches a `typeof x` whose x has
// no type yet (a const declared after the interface whose heritage names
// `(typeof xs)[number]`): a check against t waits for it.
func (c *Checker) reachesUnresolvedTypeof(t types.Type, depth int) bool {
	if t == nil || depth > 6 {
		return false
	}
	switch tt := t.(type) {
	case *types.TypeofType:
		_, unresolved := c.resolveTypeofTypeIfNeeded(tt).(*types.TypeofType)
		return unresolved
	case *types.IndexedAccessType:
		return c.reachesUnresolvedTypeof(tt.ObjectType, depth+1) || c.reachesUnresolvedTypeof(tt.IndexType, depth+1)
	case *types.KeyofType:
		return c.reachesUnresolvedTypeof(tt.OperandType, depth+1)
	case *types.UnionType:
		for _, m := range tt.Types {
			if c.reachesUnresolvedTypeof(m, depth+1) {
				return true
			}
		}
	case *types.IntersectionType:
		for _, m := range tt.Types {
			if c.reachesUnresolvedTypeof(m, depth+1) {
				return true
			}
		}
	case *types.ArrayType:
		return c.reachesUnresolvedTypeof(tt.ElementType, depth+1)
	}
	return false
}

// mentionsUndeclared reports whether t refers to a class not filled in yet or
// a generic the program declares later and that cannot be instantiated yet.
func (c *Checker) mentionsUndeclared(t types.Type, depth int) bool {
	if t == nil || depth > 8 {
		return false
	}
	switch tt := t.(type) {
	case *types.ObjectType:
		return tt.Incomplete()
	case *types.GenericTypeAliasForwardReference:
		if tt.Scope != nil {
			// Of the module that declares it, which an import cycle may not
			// have checked yet.
			resolved, found := tt.Scope(tt.AliasName)
			return !found || resolved == types.Any || notReached(resolved)
		}
		if !c.declaredTypeNames[tt.AliasName] {
			return false
		}
		_, isGeneric := c.lookupTypeNoPending(tt.AliasName).(*types.GenericType)
		return !isGeneric
	case *types.ParameterizedForwardReferenceType:
		return true
	case *types.IndexedAccessType:
		return c.mentionsUndeclared(tt.ObjectType, depth+1) || c.mentionsUndeclared(tt.IndexType, depth+1)
	case *types.KeyofType:
		return c.mentionsUndeclared(tt.OperandType, depth+1)
	case *types.MappedType:
		return c.mentionsUndeclared(tt.ConstraintType, depth+1)
	case *types.TupleType:
		return slices.ContainsFunc(tt.ElementTypes, func(e types.Type) bool { return c.mentionsUndeclared(e, depth+1) })
	case *types.UnionType:
		for _, m := range tt.Types {
			if c.mentionsUndeclared(m, depth+1) {
				return true
			}
		}
	case *types.IntersectionType:
		for _, m := range tt.Types {
			if c.mentionsUndeclared(m, depth+1) {
				return true
			}
		}
	}
	return false
}

// isDeferredComputation reports whether t holds an indexed access or a
// conditional that settleType can evaluate later.
func isDeferredComputation(t types.Type) bool {
	switch tt := t.(type) {
	case *types.IndexedAccessType, *types.ConditionalType:
		return true
	case *types.UnionType:
		for _, m := range tt.Types {
			if isDeferredComputation(m) {
				return true
			}
		}
	case *types.IntersectionType:
		for _, m := range tt.Types {
			if isDeferredComputation(m) {
				return true
			}
		}
	}
	return false
}

// holdsReference reports whether t is a reference to a type declared later, its
// type arguments known, or a union with one in it.
func holdsReference(t types.Type) bool {
	switch tt := t.(type) {
	case *types.GenericTypeAliasForwardReference:
		return !slices.ContainsFunc(tt.TypeArguments, func(arg types.Type) bool {
			switch arg.(type) {
			case *types.TypeParameterType, *types.ConditionalType, *types.IndexedAccessType, *types.KeyofType:
				return true
			}
			return false
		})
	case *types.UnionType:
		return slices.ContainsFunc(tt.Types, holdsReference)
	}
	return false
}

// isDeferredType reports whether t is a type settleType can evaluate later.
func isDeferredType(t types.Type) bool {
	switch tt := t.(type) {
	case *types.IndexedAccessType, *types.ConditionalType, *types.GenericTypeAliasForwardReference:
		return true
	case *types.ArrayType:
		return holdsReference(tt.ElementType)
	case *types.UnionType:
		for _, m := range tt.Types {
			if isDeferredType(m) {
				return true
			}
		}
	case *types.IntersectionType:
		for _, m := range tt.Types {
			if isDeferredType(m) {
				return true
			}
		}
	}
	return false
}

func (c *Checker) resolveTypeAnnotationNode(node parser.Expression) types.Type {
	if node == nil {
		// No annotation provided, perhaps default to any or handle elsewhere?
		// For now, returning nil might be okay, caller decides default.
		return nil
	}

	// Dispatch based on the structure of the type expression node
	switch node := node.(type) {
	case *parser.ThisExpression:
		if c.currentThisType != nil {
			if types.IsPolymorphicThis(c.currentThisType) {
				c.thisTypeUses++
			}
			return c.currentThisType
		}
		if c.currentClassInstanceType != nil {
			// A member's declared type: `this` is the receiver's type,
			// substituted where the member is read.
			return &types.TypeParameterType{Parameter: types.PolymorphicThis}
		}
		return types.Any

	case *parser.Identifier:
		// --- ADDED: Check if node or node.Value is nil ---
		if node == nil || node.Value == "" {
			debugPrintf("// [Checker resolveTypeAnno Ident] ERROR: Node (%p) or Node.Value is nil/empty!\n", node)
			return nil // Return nil early if node is bad
		}
		debugPrintf("// [Checker resolveTypeAnno Ident] Processing identifier: '%s'\n", node.Value)
		// --- END ADDED ---

		// --- NEW: Check if this is a type parameter first ---
		if typeParam, found := c.env.ResolveTypeParameter(node.Value); found {
			debugPrintf("// [Checker resolveTypeAnno Ident] Resolved '%s' as type parameter\n", node.Value)
			for _, own := range c.forbiddenTypeParams {
				if own == typeParam {
					// tsc's resolveName: a class's member key is outside the
					// scope of the class's type parameters.
					c.addErrorWithCode(node, errors.TS2467, "A computed property name cannot reference a type parameter from its containing type.")
					return types.Any
				}
			}
			return &types.TypeParameterType{Parameter: typeParam}
		}

		// --- NEW: Check if this is a forward reference to the current generic class ---
		if c.currentForwardRef != nil && node.Value == c.currentForwardRef.ClassName {
			debugPrintf("// [Checker resolveTypeAnno Ident] Resolved '%s' as forward reference to current generic class\n", node.Value)
			return c.currentForwardRef
		}

		// --- NEW: Check for recursive type alias resolution ---
		if c.resolvingTypeAliases[node.Value] {
			debugPrintf("// [Checker resolveTypeAnno Ident] Detected recursive reference to '%s', creating placeholder\n", node.Value)
			// Create a placeholder type for forward reference
			// This will be resolved later when the full type is available
			return aliasPlaceholder(c.env, node.Value)
		}

		// --- PRIORITIZE TYPE ALIASES: Check type alias first before checking value bindings ---
		// This ensures that when a class has both a value binding (ForwardReferenceType for constructor)
		// and a type alias (ObjectType for instance type), we use the type alias for type annotations.
		if resolvedAlias, found := c.env.ResolveType(node.Value); found {
			debugPrintf("// [Checker resolveTypeAnno Ident] Early resolved '%s' as type alias: %T\n", node.Value, resolvedAlias)
			// Check if this is a GenericType that needs instantiation with defaults
			if genericType, ok := resolvedAlias.(*types.GenericType); ok {
				debugPrintf("// [Checker resolveTypeAnno Ident] Found generic type '%s', instantiating with defaults\n", node.Value)
				// Instantiate with no explicit type arguments - will use defaults
				c.typeRefNode = node
				return c.instantiateGenericType(genericType, []types.Type{}, []parser.Expression{})
			}
			return c.settleAliasTypeofs(resolvedAlias)
		}

		// Special case: 'Object' (capital O) as a type annotation means the Object interface,
		// not the Object constructor. The constructor is callable returning 'any', but in type
		// position we want an empty object type so assignment checking works correctly.
		if node.Value == "Object" {
			obj := types.NewObjectType()
			obj.LibName = "Object"
			return obj
		}

		// --- Check if this is a forward reference or constructor defined as a regular value ---
		if value, _, found := c.env.Resolve(node.Value); found {
			debugPrintf("// [Checker resolveTypeAnno Ident] Found value for '%s': %T\n", node.Value, value)

			if forwardRef, ok := value.(*types.ForwardReferenceType); ok {
				debugPrintf("// [Checker resolveTypeAnno Ident] Found forward reference for '%s'\n", node.Value)
				return forwardRef
			}

			// Check if this is a constructor type (like Date, Array, String builtins)
			if objType, ok := value.(*types.ObjectType); ok {
				if checkerDebug {
					debugPrintf("// [Checker resolveTypeAnno Ident] '%s' is ObjectType, IsCallable: %v, IsConstructable: %v\n", node.Value, objType.IsCallable(), objType.IsConstructable())
				}

				// Check for construct signatures first (preferred for type annotations)
				if objType.IsConstructable() {
					constructSigs := objType.GetConstructSignatures()
					if checkerDebug {
						debugPrintf("// [Checker resolveTypeAnno Ident] '%s' has %d construct signatures\n", node.Value, len(constructSigs))
					}
					if len(constructSigs) > 0 {
						returnType := constructSigs[0].ReturnType
						debugPrintf("// [Checker resolveTypeAnno Ident] Found constructor type '%s', using return type: %T\n", node.Value, returnType)
						return returnType
					}
				}

				// Check for call signatures (for builtins that are callable as constructors)
				if objType.IsCallable() {
					callSigs := objType.GetCallSignatures()
					if checkerDebug {
						debugPrintf("// [Checker resolveTypeAnno Ident] '%s' has %d call signatures\n", node.Value, len(callSigs))
					}
					if len(callSigs) > 0 {
						returnType := callSigs[0].ReturnType
						debugPrintf("// [Checker resolveTypeAnno Ident] Found callable constructor type '%s', using return type: %T\n", node.Value, returnType)
						if generic, ok := returnType.(*types.GenericType); ok {
							// `Promise` without its type argument.
							c.typeRefNode = node
							return c.instantiateGenericType(generic, []types.Type{}, []parser.Expression{})
						}
						return returnType
					}
				}
			} else {
				debugPrintf("// [Checker resolveTypeAnno Ident] '%s' is not ObjectType\n", node.Value)
			}
		}

		// --- UPDATED: Prioritize alias resolution ---
		// 1. Attempt to resolve as a type alias in the environment
		resolvedAlias, found := c.env.ResolveType(node.Value)
		if found {
			debugPrintf("// [Checker resolveTypeAnno Ident] Resolved '%s' as alias: %T\n", node.Value, resolvedAlias) // ADDED DEBUG

			// Check if this is a GenericType that needs instantiation with defaults
			if genericType, ok := resolvedAlias.(*types.GenericType); ok {
				debugPrintf("// [Checker resolveTypeAnno Ident] Found generic type '%s', instantiating with defaults\n", node.Value)
				// Instantiate with no explicit type arguments - will use defaults
				c.typeRefNode = node
				return c.instantiateGenericType(genericType, []types.Type{}, []parser.Expression{})
			}

			return resolvedAlias // Successfully resolved as a non-generic alias
		}
		debugPrintf("// [Checker resolveTypeAnno Ident] '%s' not found as alias, checking primitives...\n", node.Value) // ADDED DEBUG

		// 2. If not found as an alias, check against known primitive type names
		switch node.Value {
		case "number":
			debugPrintf("// [Checker resolveTypeAnno Ident] Matched primitive: number\n") // ADDED DEBUG
			return types.Number                                                           // Returns the package-level variable 'types.Number'
		case "string":
			debugPrintf("// [Checker resolveTypeAnno Ident] Matched primitive: string\n") // ADDED DEBUG
			return types.String
		case "boolean":
			return types.Boolean
		case "null":
			return types.Null
		case "undefined":
			return types.Undefined
		case "any":
			return types.Any
		case "unknown":
			return types.Unknown
		case "never":
			return types.Never
		case "void":
			return types.Void
		case "object":
			return types.NonPrimitive
		case "const":
			// 'as const' const assertion — treat as 'any' since we don't narrow
			// to readonly literal types yet.
			return types.Any
		case "symbol":
			return types.Symbol
		case "bigint":
			return types.BigInt
		// Common DOM / browser types — not in our stdlib but frequently appear in TypeScript
		// parser conformance tests. Treat as 'any' to avoid false TS2304/TS-unknown errors.
		case "HTMLElement", "HTMLCanvasElement", "HTMLDivElement", "HTMLSpanElement",
			"HTMLAnchorElement", "HTMLImageElement", "HTMLInputElement", "HTMLButtonElement",
			"HTMLFormElement", "HTMLTableElement", "HTMLSelectElement", "HTMLTextAreaElement",
			"SVGElement", "SVGSVGElement", "SVGPathElement",
			"Event", "MouseEvent", "KeyboardEvent", "CustomEvent",
			"Node", "Element", "Document", "Window",
			"CSSStyleDeclaration", "DOMTokenList", "NodeList", "HTMLCollection",
			"XMLHttpRequest", "WebSocket", "Worker", "File", "Blob", "URL":
			return types.Any

		default:
			// 3. Check if this is an imported type (interface, type alias, etc.)
			if c.IsModuleMode() && c.moduleEnv != nil {
				importedType := c.moduleEnv.ResolveImportedType(node.Value)
				if importedType != nil && importedType != types.Any {
					debugPrintf("// [Checker resolveTypeAnno Ident] Resolved '%s' as imported type: %T\n", node.Value, importedType)
					return importedType
				}
				debugPrintf("// [Checker resolveTypeAnno Ident] '%s' not found as imported type\n", node.Value)
			}

			// 4. If neither alias, primitive, nor imported type, it's an unknown type name
			debugPrintf("// [Checker resolveTypeAnno Ident] Primitive check failed for '%s', reporting error.\n", node.Value) // ADDED DEBUG
			// Use the Identifier node itself for error reporting
			if c.isLibGlobalValue(node.Value) {
				// lib.d.ts declares an interface of this name (JSON, Atomics,
				// IArguments, ...) that Paserati models only as a value.
				return types.Any
			}
			if c.resolvePendingAlias(node.Value) {
				if t, found := c.env.ResolveType(node.Value); found {
					return t
				}
			}
			if c.declaredTypeNames[node.Value] {
				// A generic declared later whose type parameters all have
				// defaults (`e: ZodError[]` before `class ZodError<T = any>`):
				// a forward reference, instantiated with the defaults on use.
				return &types.GenericTypeAliasForwardReference{AliasName: node.Value, Scope: c.env.ResolveType}
			}
			c.addCannotFindTypeNameError(node, c.env, node.Value)
			return nil // Indicate error
		}

	case *parser.UnionTypeExpression:
		// `A | B | C` parses as ((A | B) | C); building and de-duplicating a
		// union at every level made a long union cost a cube of its length
		// in comparisons. Its members are resolved left to right and made
		// into one union instead.
		var operands []parser.Expression
		var collect func(e parser.Expression)
		collect = func(e parser.Expression) {
			if u, ok := e.(*parser.UnionTypeExpression); ok {
				collect(u.Left)
				collect(u.Right)
				return
			}
			operands = append(operands, e)
		}
		collect(node)
		members := make([]types.Type, len(operands))
		failed := false
		for i, operand := range operands {
			members[i] = c.resolveTypeAnnotation(operand)
			failed = failed || members[i] == nil
		}
		if failed {
			// Error occurred resolving a member
			return nil
		}
		return types.NewUnionType(members...)

	case *parser.IntersectionTypeExpression: // NEW: Handle intersection types
		leftType := c.resolveTypeAnnotation(node.Left)
		rightType := c.resolveTypeAnnotation(node.Right)

		if leftType == nil || rightType == nil {
			// Error occurred resolving one of the sides
			return nil
		}

		// Use NewIntersectionType constructor
		// This handles flattening and simplification automatically.
		return types.NewIntersectionType(leftType, rightType)

	// --- NEW: Handle ArrayTypeExpression ---
	case *parser.ArrayTypeExpression:
		elemType := c.resolveTypeAnnotation(node.ElementType)
		if elemType == nil {
			return nil // Error resolving element type
		}
		arrayType := &types.ArrayType{ElementType: elemType}
		// No need to set computed type on the type annotation node itself
		return arrayType

	// --- NEW: Handle TupleTypeExpression ---
	case *parser.TupleTypeExpression:
		if !node.InPattern && (node.Unmodelled || len(node.Trailing) > 0) {
			return c.variadicTupleType(node)
		}
		if node.Unmodelled {
			return &types.ArrayType{ElementType: types.Any}
		}
		var trailing []types.Type
		for _, t := range node.Trailing {
			tt := c.resolveTypeAnnotation(t)
			if tt == nil {
				return nil
			}
			trailing = append(trailing, tt)
		}
		elementTypes := []types.Type{}
		seenOptionalElement := false
		for i, elemNode := range node.ElementTypes {
			elemType := c.resolveTypeAnnotation(elemNode)
			if elemType == nil {
				return nil // Error resolving element type
			}
			isOptional := i < len(node.OptionalFlags) && node.OptionalFlags[i]
			if !isOptional && seenOptionalElement {
				c.addError(elemNode, "A required element cannot follow an optional element.")
			}
			if isOptional {
				seenOptionalElement = true
			}
			elementTypes = append(elementTypes, elemType)
		}

		// Handle rest element if present
		var restElementType types.Type
		if node.RestElement != nil {
			restType := c.resolveTypeAnnotation(node.RestElement)
			if restType == nil {
				return nil // Error resolving rest element type
			}

			if ro, ok := restType.(*types.ReadonlyType); ok {
				if _, isArray := ro.InnerType.(*types.ArrayType); isArray {
					restType = ro.InnerType
				}
			}
			switch rt := restType.(type) {
			case *types.ArrayType:
				restElementType = rt
			case *types.TupleType:
				// A spread tuple contributes its elements: [...[A, B?], ...C[]].
				flags := make([]bool, len(elementTypes))
				copy(flags, node.OptionalFlags)
				for i, et := range rt.ElementTypes {
					elementTypes = append(elementTypes, et)
					flags = append(flags, i < len(rt.OptionalElements) && rt.OptionalElements[i])
				}
				tupleType := &types.TupleType{ElementTypes: elementTypes, OptionalElements: flags, RestElementType: rt.RestElementType, Trailing: trailing}
				if rt.RestElementType == nil && len(trailing) > 0 {
					tupleType.ElementTypes = append(tupleType.ElementTypes, trailing...)
					tupleType.OptionalElements = append(tupleType.OptionalElements, make([]bool, len(trailing))...)
					tupleType.Trailing = nil
				}
				node.SetComputedType(tupleType)
				return tupleType
			case *types.InferType:
				// A conditional's pattern ([infer H, ...infer T]): T takes
				// the rest of the matched tuple (tryInferTuple).
				restElementType = rt
			case *types.TypeParameterType:
				// [...T] is T (a variadic rest parameter's `...l: [...T]`).
				if len(elementTypes) == 0 && len(trailing) == 0 {
					spread := *rt
					spread.Spread = true
					node.SetComputedType(&spread)
					return &spread
				}
				if !node.InPattern {
					return c.spreadLast(elementTypes, node.OptionalFlags, restType)
				}
				restElementType = &types.ArrayType{ElementType: types.Any}
			default:
				// tsc refuses a rest type that cannot be an array (TS2574).
				if isConcreteNonArrayType(restType) {
					var at parser.Node = node.RestElement
					if node.RestToken != nil {
						at = &parser.Identifier{Token: node.RestToken}
					}
					c.addErrorWithCode(at, errors.TS2574, "A rest element type must be an array type.")
				} else if !node.InPattern {
					return c.spreadLast(elementTypes, node.OptionalFlags, restType)
				}
				restElementType = &types.ArrayType{ElementType: types.Any}
			}
		}

		tupleType := &types.TupleType{
			ElementTypes:     elementTypes,
			OptionalElements: node.OptionalFlags, // Copy the optional flags directly
			RestElementType:  restElementType,
			Trailing:         trailing,
		}
		return tupleType

	// --- NEW: Handle Literal Type Nodes ---
	case *parser.StringLiteral:
		return &types.LiteralType{Value: vm.String(node.Value), Regular: true}
	case *parser.NumberLiteral:
		return &types.LiteralType{Value: vm.Number(node.Value), Regular: true}
	case *parser.BigIntLiteral:
		// A bigint literal type: `1n`.
		if v, ok := new(big.Int).SetString(node.Value, 0); ok {
			return &types.LiteralType{Value: vm.NewBigInt(v), Regular: true}
		}
		return types.BigInt
	case *parser.BooleanLiteral:
		return &types.LiteralType{Value: vm.BooleanValue(node.Value), Regular: true}
	case *parser.NullLiteral:
		return types.Null
	case *parser.UndefinedLiteral:
		return types.Undefined
	// Negative numeric literal types: -1, -2.5, etc.
	case *parser.PrefixExpression:
		if node.Operator == "-" {
			if numLit, ok := node.Right.(*parser.NumberLiteral); ok {
				return &types.LiteralType{Value: vm.Number(-numLit.Value), Regular: true}
			}
			if bigLit, ok := node.Right.(*parser.BigIntLiteral); ok {
				if v, ok := new(big.Int).SetString(bigLit.Value, 0); ok {
					return &types.LiteralType{Value: vm.NewBigInt(v.Neg(v)), Regular: true}
				}
			}
		}
		c.addError(node, fmt.Sprintf("unsupported type annotation node: %T", node))
		return nil
	// --- End Literal Type Nodes ---

	// --- NEW: Handle FunctionTypeExpression --- <<<
	case *parser.FunctionTypeExpression:
		return c.resolveFunctionTypeSignature(node)

	// --- NEW: Handle ObjectTypeExpression ---
	case *parser.ObjectTypeExpression:
		t := c.resolveObjectTypeSignature(node)
		if obj, ok := t.(*types.ObjectType); ok && len(node.Properties) == 0 {
			obj.EmptyTypeLiteral = true
		}
		return t

	// --- NEW: Handle GenericTypeRef ---
	case *parser.GenericTypeRef:
		if checkerDebug {
			debugPrintf("// [Checker resolveTypeAnno GenericTypeRef] Processing GenericTypeRef: %s with %d type args\n", node.Name.Value, len(node.TypeArguments))
		}
		// A qualified reference (N.Array<T>) never names a builtin.
		builtinName := node.Name.Value
		if node.Qualifier != nil {
			builtinName = ""
		}
		// Intrinsic string mappings, unless the program declares the name.
		if types.IsStringMappingName(builtinName) && len(node.TypeArguments) == 1 {
			if _, declared := c.env.ResolveType(builtinName); !declared {
				if arg := c.resolveTypeAnnotation(node.TypeArguments[0]); arg != nil {
					return types.NewStringMappingType(builtinName, arg)
				}
				return nil
			}
		}
		switch builtinName {
		case "Array":
			if len(node.TypeArguments) != 1 {
				c.addError(node, "Array requires exactly one type argument")
				return nil
			}
			elemType := c.resolveTypeAnnotation(node.TypeArguments[0])
			if elemType == nil {
				return nil // Error already reported
			}
			return &types.ArrayType{ElementType: elemType}

		case "ReadonlyArray":
			// ReadonlyArray<T> is `readonly T[]` (#637).
			if len(node.TypeArguments) != 1 {
				c.addError(node, "ReadonlyArray requires exactly one type argument")
				return nil
			}
			if elemType := c.resolveTypeAnnotation(node.TypeArguments[0]); elemType != nil {
				return types.NewReadonlyType(&types.ArrayType{ElementType: elemType})
			}
			return nil

		case "Promise":
			if len(node.TypeArguments) != 1 {
				c.addError(node, "Promise requires exactly one type argument")
				return nil
			}
			valueType := c.resolveTypeAnnotation(node.TypeArguments[0])
			if valueType == nil {
				return nil // Error already reported
			}
			// Use the global PromiseGeneric type to create a proper InstantiatedType
			if types.PromiseGeneric != nil {
				return types.NewInstantiatedType(types.PromiseGeneric, []types.Type{valueType})
			}
			// Fallback: simple ObjectType with Promise-like structure
			promiseType := types.NewObjectType()
			promiseType.WithProperty("then", types.Any)
			promiseType.WithProperty("catch", types.Any)
			return promiseType

		default:
			// Check if this is a forward reference to the current generic class
			var baseType types.Type
			var exists bool

			if node.Qualifier != nil {
				// N.G<T> / z.infer<T>: look G up in the namespace or module.
				baseType = c.resolveEnumMemberTypeExpression(&parser.MemberExpression{
					Token:    node.Token,
					Object:   node.Qualifier,
					Property: node.Name,
				})
				if baseType == nil {
					for _, arg := range node.TypeArguments {
						c.resolveTypeAnnotation(arg)
					}
					return nil
				}
				exists = true
			} else if c.currentForwardRef != nil && node.Name.Value == c.currentForwardRef.ClassName {
				debugPrintf("// [Checker resolveTypeAnno GenericTypeRef] Resolved '%s' as forward reference to current generic class\n", node.Name.Value)
				baseType = c.currentForwardRef
				exists = true
			} else {
				// Check if this is a recursive reference to the type alias being defined
				if c.resolvingTypeAliases[node.Name.Value] {
					debugPrintf("// [Checker resolveTypeAnno GenericTypeRef] Detected recursive generic reference to '%s', creating placeholder\n", node.Name.Value)
					// Create a placeholder for the recursive reference
					// We'll use a special GenericForwardReference type that includes type arguments
					// Keep the arguments: they mention the alias's own type
					// parameters (`DeepReadonly<T[K]>`), which instantiation
					// substitutes, so the reference can be expanded later (#613).
					// Speculative: an argument naming an `infer` variable that
					// isn't in scope here would report TS2304; keep the
					// placeholders then.
					args := make([]types.Type, len(node.TypeArguments))
					if !c.speculate(func() {
						for i, arg := range node.TypeArguments {
							args[i] = c.resolveTypeAnnotation(arg)
						}
					}) {
						args = make([]types.Type, len(node.TypeArguments))
					}
					return &types.GenericTypeAliasForwardReference{
						AliasName:     node.Name.Value,
						Scope:         c.env.ResolveType,
						TypeArguments: args,
					}
				}

				debugPrintf("// [Checker resolveTypeAnno GenericTypeRef] Resolving generic type '%s' in environment. Current resolving: %v\n", node.Name.Value, c.resolvingTypeAliases)

				// Check if this is a user-defined generic type
				baseType, exists = c.env.ResolveType(node.Name.Value)
				if !exists && c.resolvePendingAlias(node.Name.Value) {
					baseType, exists = c.env.ResolveType(node.Name.Value)
				}
				if exists && c.laterGenerics[node.Name.Value] {
					// `Request<P>` in a module declaring `interface Request<P>`
					// further down: not the non-generic global Request.
					switch baseType.(type) {
					case *types.GenericType, *types.TypeParameterType, *types.GenericTypeAliasForwardReference:
					default:
						exists = false
					}
				}
			}

			if !exists && node.Qualifier == nil {
				if inst := c.typedArrayInstanceType(node.Name.Value); inst != nil {
					for _, arg := range node.TypeArguments {
						c.resolveTypeAnnotation(arg)
					}
					return inst
				}
			}

			if !exists {
				// A generic declared later in the program (or imported, or from a
				// lib Paserati does not model) is only a forward reference; a name
				// nothing declares is TS2304.
				if !c.mayBeDeclaredGeneric(node.Name.Value) {
					c.addCannotFindTypeNameError(node.Name, c.env, node.Name.Value)
					for _, arg := range node.TypeArguments {
						c.resolveTypeAnnotation(arg)
					}
					return nil
				}
				debugPrintf("// [Checker resolveTypeAnno GenericTypeRef] Creating forward reference for unknown type '%s'\n", node.Name.Value)
				// Keep the arguments when they resolve, so the reference can be
				// instantiated once the generic is declared.
				args := make([]types.Type, len(node.TypeArguments))
				if !c.speculate(func() {
					for i, arg := range node.TypeArguments {
						args[i] = c.resolveTypeAnnotation(arg)
					}
				}) {
					args = make([]types.Type, len(node.TypeArguments))
				}
				return c.settleNoInfer(&types.GenericTypeAliasForwardReference{
					AliasName:     node.Name.Value,
					Scope:         c.env.ResolveType,
					TypeArguments: args,
				})
			}

			// Check if it's a ForwardReferenceType (self-reference during class definition)
			if _, ok := baseType.(*types.ForwardReferenceType); ok {
				// Create a parameterized forward reference that preserves type arguments
				if checkerDebug {
					debugPrintf("// [Checker resolveTypeAnno GenericTypeRef] Creating ParameterizedForwardReferenceType for '%s' with %d type args\n", node.Name.Value, len(node.TypeArguments))
				}

				// Resolve type arguments
				typeArgs := make([]types.Type, len(node.TypeArguments))
				for i, argExpr := range node.TypeArguments {
					argType := c.resolveTypeAnnotation(argExpr)
					if argType == nil {
						return nil // Error already reported
					}
					typeArgs[i] = argType
				}

				// Return a parameterized forward reference that preserves the type arguments
				return &types.ParameterizedForwardReferenceType{
					ClassName:     node.Name.Value,
					TypeArguments: typeArgs,
					Scope:         c.valueScope(),
				}
			}

			// An import from a module still being checked (an import cycle)
			// is a reference resolved in that module's scope: the generic
			// itself once it is declared, else a reference keeping the
			// arguments.
			if ref, ok := baseType.(*types.GenericTypeAliasForwardReference); ok && len(ref.TypeArguments) == 0 && ref.Scope != nil {
				if t, ok := ref.Scope(ref.AliasName); ok {
					if _, generic := t.(*types.GenericType); generic {
						baseType = t
					}
				}
				if _, generic := baseType.(*types.GenericType); !generic {
					args := make([]types.Type, len(node.TypeArguments))
					for i, argExpr := range node.TypeArguments {
						if args[i] = c.resolveTypeAnnotation(argExpr); args[i] == nil {
							return nil
						}
					}
					return &types.GenericTypeAliasForwardReference{AliasName: ref.AliasName, Scope: ref.Scope, TypeArguments: args}
				}
			}

			// Check if it's a GenericType
			if genericType, ok := baseType.(*types.GenericType); ok {
				// Validate type argument count
				// Check argument count - allow fewer arguments if defaults are available
				minRequired := 0
				for _, param := range genericType.TypeParameters {
					if param.Default == nil {
						minRequired++
					} else {
						break // Once we hit a parameter with a default, all following must have defaults
					}
				}

				if len(node.TypeArguments) < minRequired || len(node.TypeArguments) > len(genericType.TypeParameters) {
					if minRequired == len(genericType.TypeParameters) {
						c.addError(node, fmt.Sprintf("Generic type '%s' expects %d type arguments, got %d",
							node.Name.Value, len(genericType.TypeParameters), len(node.TypeArguments)))
					} else {
						c.addError(node, fmt.Sprintf("Generic type '%s' expects %d-%d type arguments, got %d",
							node.Name.Value, minRequired, len(genericType.TypeParameters), len(node.TypeArguments)))
					}
					return nil
				}

				// Resolve type arguments
				typeArgs := make([]types.Type, len(node.TypeArguments))
				for i, argExpr := range node.TypeArguments {
					argType := c.resolveTypeAnnotation(argExpr)
					if argType == nil {
						return nil // Error already reported
					}
					typeArgs[i] = argType
				}

				// Instantiate the generic type
				c.typeRefNode = node
				return c.instantiateGenericType(genericType, typeArgs, node.TypeArguments)
			} else if baseType == types.Any {
				// Special case: if baseType is Any (unresolved import) and we have type arguments,
				// allow it and create a placeholder generic instantiation
				// This is common for type-only imports where we don't have the full type information
				if checkerDebug {
					debugPrintf("// [Checker resolveTypeAnno GenericTypeRef] Allowing generic syntax on unresolved type '%s' with %d type args\n", node.Name.Value, len(node.TypeArguments))
				}

				// Resolve type arguments even though we don't know the base type
				typeArgs := make([]types.Type, len(node.TypeArguments))
				for i, argExpr := range node.TypeArguments {
					argType := c.resolveTypeAnnotation(argExpr)
					if argType == nil {
						return nil // Error already reported
					}
					typeArgs[i] = argType
				}

				// Return a generic forward reference that preserves the type arguments
				// This allows interface inheritance and other generic type usage to work
				return &types.GenericTypeAliasForwardReference{
					AliasName:     node.Name.Value,
					Scope:         c.env.ResolveType,
					TypeArguments: typeArgs,
				}
			} else {
				c.addErrorWithCode(node, errors.TS2315, fmt.Sprintf("Type '%s' is not generic.", node.Name.Value))
				// tsc's checkTypeReferenceNode checks the arguments all the same.
				for _, arg := range node.TypeArguments {
					c.resolveTypeAnnotation(arg)
				}
				return nil
			}
		}

	// --- NEW: Handle ConstructorTypeExpression ---
	case *parser.ConstructorTypeExpression:
		return c.resolveConstructorTypeSignature(node)

	case *parser.ReadonlyTypeExpression:
		inner := c.resolveTypeAnnotation(node.Type)
		switch inner.(type) {
		case *types.ArrayType, *types.TupleType:
			return types.NewReadonlyType(inner)
		}
		return inner

	case *parser.KeyofTypeExpression:
		return c.resolveKeyofTypeExpression(node)

	case *parser.TypeofTypeExpression:
		return c.resolveTypeofTypeExpression(node)

	case *parser.ImportTypeExpression:
		// A module is not a type: `typeof import("x")` is.
		if c.importTypeNamespace(node) != nil {
			c.addErrorWithCode(node, errors.TS1340, fmt.Sprintf("Module '%s' does not refer to a type, but is used as a type here. Did you mean 'typeof import('%s')'?", node.Specifier, node.Specifier))
		}
		return types.Any

	case *parser.InferTypeExpression:
		return c.resolveInferTypeExpression(node)

	case *parser.TypePredicateExpression:
		return c.resolveTypePredicateExpression(node)

	case *parser.MappedTypeExpression:
		return c.resolveMappedTypeExpression(node)

	case *parser.IndexedAccessTypeExpression:
		return c.resolveIndexedAccessTypeExpression(node)

	case *parser.ConditionalTypeExpression:
		return c.resolveConditionalTypeExpression(node)

	case *parser.TemplateLiteralTypeExpression:
		return c.resolveTemplateLiteralTypeExpression(node)

	case *parser.MemberExpression:
		resolved := c.resolveEnumMemberTypeExpression(node)
		if g, ok := resolved.(*types.GenericType); ok {
			// `z.Base` without type arguments: the defaults (TS2314 when a
			// parameter has none).
			return c.instantiateGenericType(g, nil, nil)
		}
		return resolved

	default:
		// If we get here, the parser created a node type that resolveTypeAnnotation doesn't handle yet.
		c.addError(node, fmt.Sprintf("unsupported type annotation node: %T", node))
		return nil // Indicate error
	}
}

// --- NEW: Helper to resolve FunctionTypeExpression nodes ---
func (c *Checker) resolveFunctionTypeSignature(node *parser.FunctionTypeExpression) types.Type {
	// If this is a generic function type, handle type parameters
	if len(node.TypeParameters) > 0 {
		return c.resolveGenericFunctionType(node)
	}

	// Non-generic function type - use existing logic
	scope := c.newSignatureScope(c.env, node.ParameterNames, node.Parameters, []parser.Expression{node.RestParameter, node.ReturnType})
	paramTypes := []types.Type{}
	for i, paramNode := range node.Parameters {
		paramType := scope.resolve(paramNode)
		if paramType == nil {
			// Error should have been added by resolveTypeAnnotation
			return nil // Indicate error by returning nil
		}
		paramTypes = append(paramTypes, paramType)
		scope.defineAt(node.ParameterNames, node.OptionalParams, i, paramType)
	}

	// Handle rest parameter if present
	var restParameterType types.Type
	if node.RestParameter != nil {
		resolvedRestType := scope.resolve(node.RestParameter)
		if resolvedRestType != nil {
			// Validate that rest parameter type is an array or tuple type
			if !isValidRestParameterType(resolvedRestType) {
				c.addErrorWithCode(node.RestParameter, errors.TS2370, "A rest parameter must be of an array type.")
				resolvedRestType = &types.ArrayType{ElementType: types.Any}
			}
		} else {
			// Default to any[] if resolution failed
			resolvedRestType = &types.ArrayType{ElementType: types.Any}
		}
		restParameterType = resolvedRestType
		scope.defineAt(node.ParameterNames, nil, len(node.Parameters), restParameterType)
	}

	var returnType types.Type = types.Any
	if node.ReturnType != nil {
		resolvedReturnType := scope.resolve(node.ReturnType)
		if resolvedReturnType == nil {
			// Error should have been added by resolveTypeAnnotation
			return nil // Indicate error by returning nil
		}
		returnType = resolvedReturnType
	}

	// Create signature
	sig := &types.Signature{
		ParameterNames:    node.ParameterNames,
		ParameterTypes:    paramTypes,
		ReturnType:        returnType,
		OptionalParams:    node.OptionalParams,
		IsVariadic:        node.RestParameter != nil,
		RestParameterType: restParameterType,
		StrictVariance:    !node.IsMethodSignature,
	}
	if node.ThisType != nil {
		sig.ThisType = c.resolveTypeAnnotation(node.ThisType)
	}

	// Create a unified ObjectType with call signature
	return types.NewFunctionType(sig)
}

// resolveGenericFunctionType handles generic function types like <T>(x: T) => T
func (c *Checker) resolveGenericFunctionType(node *parser.FunctionTypeExpression) types.Type {
	// Create the type parameter environment first so constraints/defaults can
	// reference any sibling type parameter, including later declarations.
	typeParamEnv := NewEnclosedEnvironment(c.env)
	typeParams := make([]*types.TypeParameter, len(node.TypeParameters))
	for i, paramNode := range node.TypeParameters {
		typeParam := &types.TypeParameter{
			Name:       paramNode.Name.Value,
			Const:      paramNode.IsConst,
			In:         paramNode.IsIn,
			Out:        paramNode.IsOut,
			Constraint: types.Any, // Default constraint
			Index:      i,
		}
		typeParams[i] = typeParam
		typeParamEnv.DefineTypeParameter(typeParam.Name, typeParam)
		paramNode.SetComputedType(&types.TypeParameterType{Parameter: typeParam})
	}

	originalEnv := c.env
	c.env = typeParamEnv
	for i, paramNode := range node.TypeParameters {
		typeParam := typeParams[i]

		// Handle constraint if present
		if paramNode.Constraint != nil {
			constraint := c.resolveTypeAnnotation(paramNode.Constraint)
			if constraint != nil {
				typeParam.SetConstraint(constraint)
			}
		}
		if paramNode.DefaultType != nil {
			if defaultType := c.resolveTypeAnnotation(paramNode.DefaultType); defaultType != nil {
				typeParam.Default = defaultType
			}
		}
	}

	// Resolve parameter types and return type in the new environment
	scope := c.newSignatureScope(typeParamEnv, node.ParameterNames, node.Parameters, []parser.Expression{node.RestParameter, node.ReturnType})
	paramTypes := []types.Type{}
	for i, paramNode := range node.Parameters {
		paramType := scope.resolve(paramNode)
		if paramType == nil {
			c.env = originalEnv // Restore environment
			return nil
		}
		paramTypes = append(paramTypes, paramType)
		scope.defineAt(node.ParameterNames, node.OptionalParams, i, paramType)
	}

	// Handle rest parameter if present
	var restParameterType types.Type
	if node.RestParameter != nil {
		resolvedRestType := scope.resolve(node.RestParameter)
		if resolvedRestType != nil {
			if !isValidRestParameterType(resolvedRestType) {
				c.addErrorWithCode(node.RestParameter, errors.TS2370, "A rest parameter must be of an array type.")
				resolvedRestType = &types.ArrayType{ElementType: types.Any}
			}
		} else {
			resolvedRestType = &types.ArrayType{ElementType: types.Any}
		}
		restParameterType = resolvedRestType
		scope.defineAt(node.ParameterNames, nil, len(node.Parameters), restParameterType)
	}

	var returnType types.Type = types.Any
	if node.ReturnType != nil {
		resolvedReturnType := scope.resolve(node.ReturnType)
		if resolvedReturnType == nil {
			c.env = originalEnv // Restore environment
			return nil
		}
		returnType = resolvedReturnType
	}

	// Restore original environment
	c.env = originalEnv

	// Create the function signature
	sig := &types.Signature{
		TypeParameters:    typeParams,
		ParameterNames:    node.ParameterNames,
		ParameterTypes:    paramTypes,
		ReturnType:        returnType,
		OptionalParams:    node.OptionalParams,
		IsVariadic:        node.RestParameter != nil,
		RestParameterType: restParameterType,
		StrictVariance:    !node.IsMethodSignature,
	}
	if node.ThisType != nil {
		originalEnvForThis := c.env
		c.env = typeParamEnv
		sig.ThisType = c.resolveTypeAnnotation(node.ThisType)
		c.env = originalEnvForThis
	}

	return types.NewFunctionType(sig)
}

// extractCallSignaturesFromType returns the call signatures of a function type
// used as a call-signature member. Such signatures are not methods, so they
// are compared contravariantly under strictFunctionTypes, and a generic
// function's type parameters are recorded on its signatures.
func (c *Checker) extractCallSignaturesFromType(typ types.Type) []*types.Signature {
	switch t := typ.(type) {
	case *types.ObjectType:
		if len(t.CallSigs()) > 0 {
			return strictSignatureCopies(t.CallSigs(), nil)
		}
	case *types.GenericType:
		if bodyObj, ok := t.Body.(*types.ObjectType); ok && len(bodyObj.CallSigs()) > 0 {
			return strictSignatureCopies(bodyObj.CallSigs(), t.TypeParameters)
		}
	}
	return nil
}

func (c *Checker) extractConstructSignaturesFromType(typ types.Type) []*types.Signature {
	switch t := typ.(type) {
	case *types.ObjectType:
		if len(t.ConstructSigs()) > 0 {
			return strictSignatureCopies(t.ConstructSigs(), nil)
		}
	case *types.GenericType:
		if bodyObj, ok := t.Body.(*types.ObjectType); ok && len(bodyObj.ConstructSigs()) > 0 {
			return strictSignatureCopies(bodyObj.ConstructSigs(), t.TypeParameters)
		}
	}
	return nil
}

// strictSignatureCopies copies signatures marking them as non-method (strict
// variance) and, when typeParams is given, records them as the signatures' own
// type parameters.
func strictSignatureCopies(sigs []*types.Signature, typeParams []*types.TypeParameter) []*types.Signature {
	out := make([]*types.Signature, len(sigs))
	for i, sig := range sigs {
		cp := *sig
		cp.StrictVariance = true
		if len(typeParams) > 0 && len(cp.TypeParameters) == 0 {
			cp.TypeParameters = append([]*types.TypeParameter(nil), typeParams...)
		}
		out[i] = &cp
	}
	return out
}

// --- NEW: Helper to resolve ObjectTypeExpression nodes ---
func (c *Checker) resolveObjectTypeSignature(node *parser.ObjectTypeExpression) types.Type {
	c.checkImplicitAnyTypeLiteralMembers(node.Properties)
	c.checkDuplicateTypeLiteralMembers(node)
	properties := make(map[string]types.Type)
	var propertyOrder []string
	propertyDocs := make(map[string]string)
	optionalProperties := make(map[string]bool)
	readOnlyProperties := make(map[string]bool)
	var callSignatures []*types.Signature
	var constructSignatures []*types.Signature
	var indexSignatures []*types.IndexSignature
	var writeTypes map[string]types.Type

	for _, prop := range node.Properties {
		if prop.IsCallSignature {
			if prop.Type != nil {
				propType := c.resolveTypeAnnotation(prop.Type)
				if sigs := c.extractCallSignaturesFromType(propType); len(sigs) > 0 {
					callSignatures = append(callSignatures, sigs...)
					continue
				}
			}

			// Handle call signature like (param: type): returnType
			var paramTypes []types.Type
			for _, paramNode := range prop.Parameters {
				paramType := c.resolveTypeAnnotation(paramNode)
				if paramType == nil {
					paramType = types.Any
				}
				paramTypes = append(paramTypes, paramType)
			}

			returnType := c.resolveTypeAnnotation(prop.ReturnType)
			if returnType == nil {
				returnType = types.Any
			}

			// Create a signature
			sig := &types.Signature{
				ParameterTypes: paramTypes,
				ReturnType:     returnType,
				StrictVariance: true,
				// Note: Object type call signatures don't track optional parameters for now
			}

			callSignatures = append(callSignatures, sig)
		} else if prop.IsConstructSignature {
			if prop.Type != nil {
				propType := c.resolveTypeAnnotation(prop.Type)
				if sigs := c.extractConstructSignaturesFromType(propType); len(sigs) > 0 {
					constructSignatures = append(constructSignatures, sigs...)
				}
			}
		} else if prop.IsIndexSignature {
			// Handle index signature like [key: string]: Type
			// For now, we'll add them to IndexSignatures field of ObjectType
			keyType := c.resolveTypeAnnotation(prop.KeyType)
			if keyType == nil {
				keyType = types.Any
			}
			valueType := c.resolveTypeAnnotation(prop.ValueType)
			if valueType == nil {
				valueType = types.Any
			}

			indexSig := &types.IndexSignature{
				KeyType:   keyType,
				ValueType: valueType,
				Readonly:  prop.Readonly,
				ParamName: identName(prop.KeyName),
			}

			// We'll add this to the ObjectType's IndexSignatures field
			if checkerDebug {
				debugPrintf("// [Checker ObjectType] Index signature [%s: %s]: %s\n",
					prop.KeyName.Value, keyType.String(), valueType.String())
			}

			// Add to our collected index signatures
			c.reportDuplicateIndexSignature(prop.KeyName, indexSignatures, indexSig)
			indexSignatures = append(indexSignatures, indexSig)

		} else if prop.IsComputedProperty {
			// This is a computed property: [expr]: Type
			if prop.ComputedName != nil {
				// check for undefined identifiers in computed key; before
				// the declarations are hoisted (a top-level alias), later.
				// A type member's key may name a type-only import.
				if c.computedKeysChecked {
					savedTypeOnly := c.typeOnlyUseAllowed
					c.typeOnlyUseAllowed = true
					c.visit(prop.ComputedName)
					c.typeOnlyUseAllowed = savedTypeOnly
				} else {
					c.deferredComputedKeyChecks = append(c.deferredComputedKeyChecks, deferredComputedKeyCheck{expr: prop.ComputedName, env: c.env, typeLiteral: true, typeContext: true, typeOnlyOK: true})
				}
			}
			propType := c.resolveTypeAnnotation(prop.Type)
			if propType == nil {
				propType = types.Any
			}

			// Try to extract a constant property name from the computed expression
			computedName := c.extractConstantPropertyName(prop.ComputedName)
			if computedName != "" {
				// We can resolve this to a concrete property name
				types.SetOrdered(properties, &propertyOrder, computedName, propType)
				if prop.Optional {
					optionalProperties[computedName] = true
				}
				if checkerDebug {
					debugPrintf("// [Checker ObjectType] Computed property '%s': %s\n",
						computedName, propType.String())
				}
			} else {
				// Dynamic computed property - treat as index signature for now
				debugPrintf("// [Checker ObjectType] Dynamic computed property, treating as index signature\n")
				keyType := types.String // Assume string keys for now
				if c.computedKeyIsSymbol(prop.ComputedName) {
					// FIXME: approximates the unique symbol member (see the
					// interface case).
					keyType = types.Symbol
				}
				indexSignature := &types.IndexSignature{
					KeyType:    keyType,
					Synthetic:  true,
					ValueType:  propType,
					SymbolName: symbolMemberName(prop.ComputedName, prop.Optional),
				}
				indexSignatures = append(indexSignatures, indexSignature)
			}
		} else if prop.Name != nil {
			// Regular property or method
			propType := c.resolveTypeAnnotation(prop.Type)
			if propType == nil {
				propType = types.Any
			}
			if _, exists := properties[prop.Name.Value]; exists {
				if optionalProperties[prop.Name.Value] != prop.Optional {
					c.addError(prop.Name, fmt.Sprintf("All declarations of '%s' must have identical optionality.", prop.Name.Value))
				}
			}
			// Method overloads: `m(x: number): number; m(s: string): string;`
			// accumulate into one callable type with several call signatures.
			if prev, exists := properties[prop.Name.Value]; exists {
				prevSigs, prevOk := overloadableCallSignatures(prev)
				curSigs, curOk := overloadableCallSignatures(propType)
				if prevOk && curOk {
					merged := &types.ObjectType{}
					merged.Materialize()
					merged.CallSignatures = append(merged.CallSigs(), prevSigs...)
					merged.Materialize()
					merged.CallSignatures = append(merged.CallSigs(), curSigs...)
					propType = merged
				}
			}
			types.SetOrdered(properties, &propertyOrder, prop.Name.Value, propType)
			if prop.Doc != "" {
				propertyDocs[prop.Name.Value] = prop.Doc
			}
			if prop.Optional {
				optionalProperties[prop.Name.Value] = true
			}
			if prop.Readonly {
				readOnlyProperties[prop.Name.Value] = true
			}
			if prop.WriteType != nil {
				if t := c.resolveTypeAnnotation(prop.WriteType); t != nil {
					if writeTypes == nil {
						writeTypes = map[string]types.Type{}
					}
					writeTypes[prop.Name.Value] = t
				}
			}
			if checkerDebug {
				debugPrintf("// [Checker ObjectType] Property '%s'%s: %s\n",
					prop.Name.Value,
					func() string {
						if prop.Optional {
							return "?"
						} else {
							return ""
						}
					}(),
					propType.String())
			}
		}
		// Skip properties with nil names that aren't call signatures
	}

	// Create a unified ObjectType
	objectType := &types.ObjectType{
		Properties:          properties,
		PropertyOrder:       propertyOrder,
		PropertyDocs:        propertyDocs,
		OptionalProperties:  optionalProperties,
		ReadOnlyProperties:  readOnlyProperties,
		WriteTypes:          writeTypes,
		CallSignatures:      callSignatures,
		ConstructSignatures: constructSignatures,
		IndexSignatures:     indexSignatures,
	}

	for _, prop := range node.Properties {
		if prop.Name != nil {
			noteNameAsString(objectType, prop.Name)
		}
	}

	// Properties of a type literal are constrained by its index signatures.
	if len(indexSignatures) > 0 {
		for _, prop := range node.Properties {
			if prop.IsCallSignature || prop.IsConstructSignature || prop.IsIndexSignature {
				continue
			}
			if prop.IsComputedProperty && prop.ComputedName != nil {
				if name := c.extractConstantPropertyName(prop.ComputedName); name != "" {
					c.checkPropertyAgainstIndexSignatures(nil, prop.ComputedName, name, properties[name], indexSignatures)
				}
				continue
			}
			if prop.Name == nil {
				continue
			}
			c.checkPropertyAgainstIndexSignaturesNamed(nil, prop.Name, prop.Name.Value, numericLiteralKey(prop.Name), properties[prop.Name.Value], indexSignatures)
		}
	}

	// If it's a pure callable object with no properties and exactly one signature,
	// we can make it a pure function type for better type display
	if len(properties) == 0 && len(callSignatures) == 1 && len(constructSignatures) == 0 && len(indexSignatures) == 0 {
		// Create a fresh object to ensure we get a "pure function"
		// (the IsPureFunction helper method will return true)
		return types.NewFunctionType(callSignatures[0])
	}

	return objectType
}

// --- NEW: Helper to resolve ConstructorTypeExpression nodes ---
func (c *Checker) resolveConstructorTypeSignature(node *parser.ConstructorTypeExpression) types.Type {
	originalEnv := c.env
	var sigTypeParams []*types.TypeParameter
	if len(node.TypeParameters) > 0 {
		typeParamEnv := NewEnclosedEnvironment(c.env)
		typeParams := make([]*types.TypeParameter, len(node.TypeParameters))
		sigTypeParams = typeParams
		for i, paramNode := range node.TypeParameters {
			typeParam := &types.TypeParameter{
				Name:       paramNode.Name.Value,
				Const:      paramNode.IsConst,
				In:         paramNode.IsIn,
				Out:        paramNode.IsOut,
				Constraint: types.Any,
				Index:      i,
			}
			typeParams[i] = typeParam
			typeParamEnv.DefineTypeParameter(typeParam.Name, typeParam)
			paramNode.SetComputedType(&types.TypeParameterType{Parameter: typeParam})
		}

		c.env = typeParamEnv
		for i, paramNode := range node.TypeParameters {
			if paramNode.Constraint != nil {
				c.checkTypeRefDefined(paramNode.Constraint)
				if constraint := c.resolveTypeAnnotation(paramNode.Constraint); constraint != nil {
					typeParams[i].SetConstraint(constraint)
				}
			}
			if paramNode.DefaultType != nil {
				if defaultType := c.resolveTypeAnnotation(paramNode.DefaultType); defaultType != nil {
					typeParams[i].Default = defaultType
				}
			}
		}
		defer func() { c.env = originalEnv }()
	}

	scope := c.newSignatureScope(c.env, node.ParameterNames, node.Parameters, []parser.Expression{node.RestParameter, node.ReturnType})
	paramTypes := []types.Type{}
	for i, paramNode := range node.Parameters {
		paramType := scope.resolve(paramNode)
		if paramType == nil {
			// Error should have been added by resolveTypeAnnotation
			return nil // Indicate error by returning nil
		}
		paramTypes = append(paramTypes, paramType)
		scope.defineAt(node.ParameterNames, node.OptionalParams, i, paramType)
	}

	var restParameterType types.Type
	if node.RestParameter != nil {
		resolvedRestType := scope.resolve(node.RestParameter)
		if resolvedRestType != nil {
			if !isValidRestParameterType(resolvedRestType) {
				c.addErrorWithCode(node.RestParameter, errors.TS2370, "A rest parameter must be of an array type.")
				resolvedRestType = &types.ArrayType{ElementType: types.Any}
			}
		} else {
			resolvedRestType = &types.ArrayType{ElementType: types.Any}
		}
		restParameterType = resolvedRestType
		scope.defineAt(node.ParameterNames, nil, len(node.Parameters), restParameterType)
	}

	var constructedType types.Type = types.Any
	if node.ReturnType != nil {
		resolvedReturnType := scope.resolve(node.ReturnType)
		if resolvedReturnType == nil {
			// Error should have been added by resolveTypeAnnotation
			return nil // Indicate error by returning nil
		}
		constructedType = resolvedReturnType
	}

	// Create signature
	sig := &types.Signature{
		TypeParameters:    sigTypeParams,
		ParameterNames:    node.ParameterNames,
		ParameterTypes:    paramTypes,
		ReturnType:        constructedType,
		OptionalParams:    node.OptionalParams,
		IsVariadic:        node.RestParameter != nil,
		RestParameterType: restParameterType,
		StrictVariance:    true,
		IsAbstract:        node.IsAbstract,
	}

	// Create a unified ObjectType with constructor signature
	return types.NewConstructorType(sig)
}

// Resolves parameter and return type annotations within the given environment.
// Returns a types.Signature for the unified type system
func (c *Checker) resolveFunctionLiteralSignature(node *parser.FunctionLiteral, env *Environment) *types.Signature {
	paramTypes := []types.Type{}
	var optionalParams []bool

	if len(node.TypeParameters) > 0 {
		typeParamEnv := NewEnclosedEnvironment(env)
		typeParams := make([]*types.TypeParameter, len(node.TypeParameters))
		for i, paramNode := range node.TypeParameters {
			typeParam := &types.TypeParameter{
				Name:       paramNode.Name.Value,
				Const:      paramNode.IsConst,
				In:         paramNode.IsIn,
				Out:        paramNode.IsOut,
				Constraint: types.Any,
				Index:      i,
			}
			typeParams[i] = typeParam
			typeParamEnv.DefineTypeParameter(typeParam.Name, typeParam)
			paramNode.SetComputedType(&types.TypeParameterType{Parameter: typeParam})
		}

		originalEnv := c.env
		c.env = typeParamEnv
		for i, paramNode := range node.TypeParameters {
			if paramNode.Constraint != nil {
				if constraint := c.resolveTypeAnnotation(paramNode.Constraint); constraint != nil {
					typeParams[i].SetConstraint(constraint)
				}
			}
			if paramNode.DefaultType != nil {
				if defaultType := c.resolveTypeAnnotation(paramNode.DefaultType); defaultType != nil {
					typeParams[i].Default = defaultType
				}
			}
		}
		c.env = originalEnv
		env = typeParamEnv
	}

	scope := c.functionSignatureScope(env, node.Parameters, node.RestParameter, node.ReturnTypeAnnotation)

	// Create a temporary environment that will progressively accumulate parameters
	// This allows later parameters to reference earlier ones in their default values
	tempEnv := NewEnclosedEnvironment(env) // Create child environment

	for _, paramNode := range node.Parameters {
		var resolvedParamType types.Type
		if paramNode.TypeAnnotation != nil {
			resolvedParamType = scope.resolve(paramNode.TypeAnnotation)
		}

		// NEW: If no type annotation but has default value, infer type from default value
		if resolvedParamType == nil && paramNode.DefaultValue != nil {
			// Use the temporary environment that includes previously defined parameters
			originalEnv := c.env
			c.env = tempEnv                 // Use progressive environment that includes earlier parameters
			c.visit(paramNode.DefaultValue) // This will set the computed type
			c.env = originalEnv             // Restore original environment

			defaultValueType := paramNode.DefaultValue.GetComputedType()
			if defaultValueType != nil {
				// Widen literal types for parameter inference (like let/const inference)
				resolvedParamType = c.rel.GetWidenedType(defaultValueType)
				paramName := "<destructuring>"
				if paramNode.Name != nil {
					paramName = paramNode.Name.Value
				}
				if checkerDebug {
					debugPrintf("// [Checker resolveFuncLitType] Inferred parameter '%s' type from default value: %s -> %s\n",
						paramName, defaultValueType.String(), resolvedParamType.String())
				}
			}
		}

		if resolvedParamType == nil {
			resolvedParamType = types.Any // Default to Any if no annotation or resolution failed
		}
		paramTypes = append(paramTypes, resolvedParamType)
		scope.defineParam(paramNode, resolvedParamType)

		// Add this parameter to the temporary environment BEFORE checking its default value
		// This way, the next parameter's default value can reference this parameter
		// Skip 'this' parameters as they don't have names and don't go into the scope
		// Skip destructuring parameters as they don't have a single name (bindings are added during destructuring)
		if !paramNode.IsThis && !paramNode.IsDestructuring {
			tempEnv.Define(paramNode.Name.Value, resolvedParamType, false) // false = not const
		}

		// Validate default value if present (skip if we already visited it for inference)
		if paramNode.DefaultValue != nil && paramNode.TypeAnnotation != nil {
			// Only validate if we had an explicit annotation (inference case already visited above)
			// Use the temporary environment that includes previously defined parameters
			originalEnv := c.env
			c.env = tempEnv // Use progressive environment that includes earlier parameters
			// The declared type is the default's contextual type: `path:
			// readonly string[] = []` is not an unknown[].
			c.visitWithContext(paramNode.DefaultValue, &ContextualType{ExpectedType: resolvedParamType, IsContextual: true})
			c.env = originalEnv // Restore original environment

			defaultValueType := paramNode.DefaultValue.GetComputedType()
			if defaultValueType != nil && !c.assignableToFresh(paramNode.DefaultValue, defaultValueType, resolvedParamType) {
				var errNode parser.Node = paramNode.DefaultValue
				if paramNode.Name != nil {
					errNode = paramNode.Name
				}
				c.reportNotAssignable(errNode, paramNode.DefaultValue, defaultValueType, resolvedParamType, headAssign)
			}
		}

		// Parameter is optional if explicitly marked OR has a default value
		isOptional := paramNode.Optional || (paramNode.DefaultValue != nil)
		optionalParams = append(optionalParams, isOptional)
	}

	// Handle rest parameter if present
	var restParameterType types.Type
	if node.RestParameter != nil {
		var resolvedRestType types.Type
		if node.RestParameter.TypeAnnotation != nil {
			resolvedRestType = scope.resolve(node.RestParameter.TypeAnnotation)

			// Rest parameter type should be an array or tuple type
			if resolvedRestType != nil {
				if !isValidRestParameterType(resolvedRestType) {
					c.addErrorWithCode(node.RestParameter.TypeAnnotation, errors.TS2370, "A rest parameter must be of an array type.")
					resolvedRestType = &types.ArrayType{ElementType: types.Any}
				}
			}
		}

		if resolvedRestType == nil {
			// Default to any[] if no annotation
			resolvedRestType = &types.ArrayType{ElementType: types.Any}
		}

		restParameterType = resolvedRestType
		node.RestParameter.ComputedType = restParameterType
		scope.defineRest(node.RestParameter, restParameterType)
	}

	var resolvedReturnType types.Type         // Keep as interface type
	var resolvedTypeFromAnnotation types.Type // Temp variable, also interface type

	funcNameForLog := "<anonymous_resolve>"
	if node.Name != nil {
		funcNameForLog = node.Name.Value
	}

	if node.ReturnTypeAnnotation != nil {
		debugPrintf("// [Checker resolveFuncLitType] Resolving return annotation (%T) for func '%s'\n", node.ReturnTypeAnnotation, funcNameForLog)
		// Assign to the temporary variable first
		resolvedTypeFromAnnotation = scope.resolve(node.ReturnTypeAnnotation)
		debugPrintf("// [Checker resolveFuncLitType] resolveTypeAnnotation returned: Ptr=%p, Type=%T, Value=%#v for func '%s'\n", resolvedTypeFromAnnotation, resolvedTypeFromAnnotation, resolvedTypeFromAnnotation, funcNameForLog)
		// DO NOT assign to resolvedReturnType here yet
	} else {
		debugPrintf("// [Checker resolveFuncLitType] No return type annotation for func '%s'\n", funcNameForLog)
		resolvedTypeFromAnnotation = nil // Ensure temp var is nil if no annotation
	}

	// Now, assign the result from the temporary variable to the main one
	resolvedReturnType = resolvedTypeFromAnnotation
	debugPrintf("// [Checker resolveFuncLitType] Assigned final resolvedReturnType: Ptr=%p, Type=%T, Value=%#v for func '%s'\n", resolvedReturnType, resolvedReturnType, resolvedReturnType, funcNameForLog) // ADDED LOG

	// The final check should now behave correctly
	if resolvedReturnType == nil {
		debugPrintf("// [Checker resolveFuncLitType] Final check: resolvedReturnType is nil for func '%s'\n", funcNameForLog)
		// resolvedReturnType = nil // It's already nil, no need to re-assign
	} else {
		debugPrintf("// [Checker resolveFuncLitType] Final check: resolvedReturnType is NOT nil (Ptr=%p) for func '%s'\n", resolvedReturnType, funcNameForLog)
	}

	// Return a unified Signature
	sig := &types.Signature{
		TypeParameters:    c.signatureTypeParameters(node.TypeParameters),
		ParameterNames:    parameterNameStrings(node.Parameters, node.RestParameter),
		ParameterTypes:    paramTypes,
		ReturnType:        resolvedReturnType, // Use the value assigned outside the if
		OptionalParams:    optionalParams,
		IsVariadic:        node.RestParameter != nil,
		RestParameterType: restParameterType,
	}
	dropThisParam(sig, node.Parameters)
	return sig
}

// instantiateGenericType creates a concrete type by substituting type arguments
// into a GenericType's body type
func (c *Checker) instantiateGenericType(genericType *types.GenericType, typeArgs []types.Type, typeArgNodes []parser.Expression) types.Type {
	debugPrintf("// [InstantiateGeneric] === INSTANTIATING GENERIC TYPE ===\n")
	debugPrintf("// [InstantiateGeneric] Generic name: %s\n", genericType.Name)
	if checkerDebug {
		debugPrintf("// [InstantiateGeneric] Body type: %s (Go type: %T)\n", genericType.Body.String(), genericType.Body)
	}
	// Handle default type parameters when fewer arguments are provided
	finalTypeArgs := make([]types.Type, len(genericType.TypeParameters))

	// Fill in provided type arguments
	for i := 0; i < len(typeArgs) && i < len(genericType.TypeParameters); i++ {
		finalTypeArgs[i] = typeArgs[i]
	}

	// Fill in defaults for missing type arguments
	for i := len(typeArgs); i < len(genericType.TypeParameters); i++ {
		typeParam := genericType.TypeParameters[i]
		if typeParam.Default != nil {
			// A default may name earlier parameters (`B = A`): substitute
			// the arguments chosen so far (#616).
			earlier := make(map[string]types.Type, i)
			for j := 0; j < i; j++ {
				earlier[genericType.TypeParameters[j].Name] = finalTypeArgs[j]
			}
			finalTypeArgs[i] = c.substituteTypes(typeParam.Default, earlier)
			if checkerDebug {
				debugPrintf("// [Checker] Using default type '%s' for parameter '%s'\n",
					typeParam.Default.String(), typeParam.Name)
			}
		} else if c.inJavaScriptFile() && !c.noImplicitAny {
			// A JSDoc type may leave them out.
			finalTypeArgs[i] = types.Any
		} else {
			// Error: no type argument provided and no default (TS2314 / TS2707)
			minArgs := len(genericType.TypeParameters)
			for minArgs > 0 && genericType.TypeParameters[minArgs-1].Default != nil {
				minArgs--
			}
			if minArgs < len(genericType.TypeParameters) {
				c.reportGenericArity(errors.TS2707, fmt.Sprintf("Generic type '%s' requires between %d and %d type arguments.", genericType.Name, minArgs, len(genericType.TypeParameters)))
			} else {
				c.reportGenericArity(errors.TS2314, fmt.Sprintf("Generic type '%s' requires %d type argument(s).", genericType.Name, minArgs))
			}
			return types.Any
		}
	}

	if checkerDebug {
		var typeStrs []string
		for _, t := range finalTypeArgs {
			typeStrs = append(typeStrs, t.String())
		}
		debugPrintf("// [Checker] Instantiating generic type '%s' with args [%s]\n",
			genericType.Name, strings.Join(typeStrs, ", "))
	}

	for i, typeParam := range genericType.TypeParameters {
		if it, ok := finalTypeArgs[i].(*types.InferType); ok && typeParam.Constraint != nil && !c.typeContainsTypeParameter(typeParam.Constraint) {
			c.noteImpliedInferConstraint(it, typeParam.Constraint)
		}
	}

	// Create substitution map from type parameters to concrete types. Use it for
	// constraint validation too, since constraints may reference sibling type
	// parameters, e.g. <T extends U, U extends Array<number>>.
	substitution := make(map[string]types.Type)
	for i, typeParam := range genericType.TypeParameters {
		substitution[typeParam.Name] = finalTypeArgs[i]
	}

	// Validate constraints before instantiation (not in a library file under
	// skipLibCheck). Only a reference written here is checked (typeArgNodes
	// non-nil, empty for one taking every default): an instantiation made
	// while expanding a declaration (`or<T>(o: T): ZodUnion<[this, T]>`
	// reached through an alias) was checked where it was declared.
	for i, typeParam := range genericType.TypeParameters {
		if typeParam.Constraint != nil && !c.skipValidation() && typeArgNodes != nil {
			argType := c.resolveTypeofTypeIfNeeded(finalTypeArgs[i])
			if _, deferred := argType.(*types.TypeofType); deferred {
				// `typeof X` before X has a type (a hoisted alias): there is
				// nothing to check yet.
				continue
			}
			if _, access := argType.(*types.IndexedAccessType); access {
				argType = c.resolveDeferredTypeofIndex(argType, false)
				if c.reachesUnresolvedTypeof(argType, 0) {
					c.deferTypeofArgument(argType, typeParam, substitution, c.typeArgNode(typeArgNodes, i))
					continue
				}
			}
			origArg := argType
			// A type parameter argument satisfies the constraint through its
			// own: PassthroughType<UnknownKeys> inside a generic whose
			// UnknownKeys extends UnknownKeysParam.
			for depth := 0; depth < 8; depth++ {
				tp, ok := argType.(*types.TypeParameterType)
				if ok && tp.ThisOf != nil {
					argType = tp.ThisOf
					break
				}
				if !ok || tp.Parameter == nil || tp.Parameter.Constraint == nil {
					break
				}
				argType = tp.Parameter.Constraint
			}
			constraintType := c.substituteTypes(typeParam.Constraint, substitution)

			if checkerDebug {
				debugPrintf("// [Checker] Checking constraint: %s extends %s\n",
					argType.String(), constraintType.String())
			}

			// A later parameter of the list being declared, whose constraint
			// is still to come: <K extends Keys<N>, N extends number>.
			param, isParam := argType.(*types.TypeParameterType)
			if isParam && c.constraintsToCome[param.Parameter] || reachesPending(origArg, 0, nil) || reachesPending(argType, 0, nil) || reachesPending(constraintType, 0, nil) || c.reachesUnresolvedTypeof(constraintType, 0) || c.awaitsUndeclaredAlias(argType) {
				// A class or interface not filled in yet is reachable (a
				// hoisted alias names it, or `interface BB extends AA<BB>`
				// names BB in its own heritage): its members are filled in
				// place later, so the check runs once all declarations are
				// done.
				argNode := c.typeArgNode(typeArgNodes, i)
				arg, constraint := argType, constraintType
				satisfied := c.satisfiesTypeArgConstraint(origArg, constraintType)
				c.deferRelationCheck(func() {
					if satisfied() {
						return
					}
					// `(typeof xs)[number]` reads as its value once xs is typed.
					if ia, ok := constraint.(*types.IndexedAccessType); ok && !c.reachesUnresolvedTypeof(constraint, 0) {
						if _, wasTypeof := ia.ObjectType.(*types.TypeofType); wasTypeof {
							if computed := c.computeIndexedAccessType(c.resolveTypeofTypeIfNeeded(ia.ObjectType), ia.IndexType); computed != nil {
								constraint = computed
							}
						}
					}
					msg := fmt.Sprintf("Type '%s' does not satisfy the constraint '%s'.", arg.String(), constraint.String())
					if argNode != nil {
						c.addErrorWithCode(argNode, errors.TS2344, msg)
					} else {
						c.addGenericError(msg)
					}
				})
				continue
			}

			// Check if the type argument satisfies the constraint
			if !c.satisfiesTypeArgConstraint(origArg, constraintType)() {
				// Create a more detailed error message with proper node position
				errorMsg := fmt.Sprintf("Type '%s' does not satisfy the constraint '%s'.",
					argType.String(), constraintType.String())

				// Use the specific type argument node for accurate error positioning
				if i < len(typeArgNodes) && typeArgNodes[i] != nil {
					c.addErrorWithCode(typeArgNodes[i], errors.TS2344, errorMsg)
				} else if c.typeRefNode != nil {
					c.addErrorWithCode(c.typeRefNode, errors.TS2344, errorMsg)
				} else {
					c.addGenericError(errorMsg)
				}
				return types.Any // Return any type to allow compilation to continue
			}
		}
	}

	// Perform type substitution on the body type. Once the generic's own
	// declaration is complete its body no longer changes, so the result is
	// cached per argument identities (the arguments are referenced, not
	// copied, so they may still be filling in).
	cacheable := c.instCache.complete[genericType]
	if _, isObject := genericType.Body.(*types.ObjectType); !isObject && len(c.instCache.awaiting) > 0 {
		// An alias (Omit<B, "k">) may have been evaluated as far as an
		// interface without its bases allows.
		cacheable = false
	}
	if !cacheable && isOwnTypeParameters(genericType, finalTypeArgs) {
		// `next?: Node<T>` inside `interface Node<T>`: the declared type
		// itself. Substituting would copy the body as declared so far,
		// without the members after this one.
		return genericType.Body
	}
	key := genericInstKey{generic: genericType, args: typeListKey(finalTypeArgs)}
	if cacheable {
		if cached, hit := c.instCache.inst[key]; hit {
			return cached
		}
	}
	var instantiatedType types.Type
	if body := interfaceBody(genericType); body != nil && (body.This != nil || !cacheable) {
		instantiatedType = c.instantiateInterface(body, substitution)
	} else {
		instantiatedType = c.substituteTypes(genericType.Body, substitution)
	}
	if !cacheable {
		if obj, ok := instantiatedType.(*types.ObjectType); ok && obj != genericType.Body {
			if _, bodyIsObject := genericType.Body.(*types.ObjectType); bodyIsObject {
				c.instCache.early[genericType] = append(c.instCache.early[genericType], earlyInstance{obj, substitution})
			}
		}
	}
	if obj, ok := instantiatedType.(*types.ObjectType); ok && obj != genericType.Body {
		if genericType.InstanceType != nil {
			// A class constructor: the instances it constructs instantiate
			// the class's instance generic (`extends ZodType<string, ...>`
			// instantiates the constructor).
			for _, sig := range obj.ConstructSigs() {
				if inst, ok := sig.ReturnType.(*types.ObjectType); ok && inst.Instantiates == nil &&
					len(inst.GenericArgs) == len(genericType.InstanceType.TypeParameters) {
					inst.Instantiates = genericType.InstanceType
					c.instCache.refilled[genericType.InstanceType] = append(c.instCache.refilled[genericType.InstanceType], inst)
				}
			}
		} else if obj.Instantiates == nil && len(obj.GenericArgs) == len(genericType.TypeParameters) {
			obj.Instantiates = genericType
		}
		if cacheable && obj.Instantiates == genericType && c.genericClosed(genericType) {
			obj.ClosedInstance = true
		}
	}
	if cacheable {
		if len(c.instCache.inst) > 1<<18 {
			clear(c.instCache.inst)
		}
		c.instCache.inst[key] = instantiatedType
		if obj, ok := instantiatedType.(*types.ObjectType); c.unsettled.getters > 0 && (!ok || obj.Instantiates != genericType) {
			c.unsettled.aliases = append(c.unsettled.aliases, key)
		}
	}

	if checkerDebug {
		debugPrintf("// [Checker] Instantiated type: %s\n", instantiatedType.String())
	}
	return instantiatedType
}

// isOwnTypeParameters reports whether args are the generic's own type
// parameters, in order.
func isOwnTypeParameters(generic *types.GenericType, args []types.Type) bool {
	if len(args) != len(generic.TypeParameters) || generic.Body == nil {
		return false
	}
	for i, arg := range args {
		tp, ok := arg.(*types.TypeParameterType)
		if !ok || tp.Parameter != generic.TypeParameters[i] {
			return false
		}
	}
	return true
}

// substituteTypes recursively substitutes TypeParameterType with concrete types
func (c *Checker) substituteTypes(t types.Type, substitution map[string]types.Type) types.Type {
	return c.substituteTypesWithVisited(t, substitution, make(map[types.Type]types.Type))
}

func (c *Checker) substituteTypesWithVisited(t types.Type, substitution map[string]types.Type, visited map[types.Type]types.Type) types.Type {
	switch t.(type) {
	case nil:
		return nil
	case *types.ConditionalType:
		// Deferred types share their parts: an argument that waits for a
		// parameter is in every place that names it. Substituted once per
		// place, the parts would no longer be shared, and there would be
		// more of them at each level (expect-type's DeepBrandPropNotes).
		// Remembering the conditional types is enough to prevent that, and
		// remembering all would cost more than it saves.
		if done, ok := visited[t]; ok {
			return done
		}
		result := c.substituteIn(t, substitution, visited)
		visited[t] = result
		return result
	}
	return c.substituteIn(t, substitution, visited)
}

func (c *Checker) substituteIn(t types.Type, substitution map[string]types.Type, visited map[types.Type]types.Type) types.Type {

	switch typ := t.(type) {
	case *types.TypePredicateType:
		// `x is S` instantiates its tested type, as tsc's
		// instantiateTypePredicate does.
		if inner := c.substituteTypesWithVisited(typ.Type, substitution, visited); inner != typ.Type {
			return &types.TypePredicateType{ParameterName: typ.ParameterName, Type: inner, Asserts: typ.Asserts}
		}
		return typ
	case *types.InferType:
		if replacement, exists := substitution[inferKey(typ.TypeParameter)]; exists {
			return replacement
		}
		return typ
	case *types.TypeParameterType:
		// Replace type parameter with concrete type
		if replacement, exists := substitution[typ.Parameter.Name]; exists {
			if checkerDebug {
				debugPrintf("// [Checker] Substituting %s -> %s\n", typ.Parameter.Name, replacement.String())
			}
			return replacement
		}
		// Type parameter not found in substitution - this shouldn't happen if validation is correct
		debugPrintf("// [Checker] WARNING: Type parameter '%s' not found in substitution map\n", typ.Parameter.Name)
		return typ

	case *types.ForwardReferenceType:
		// Forward references should not appear in instantiated types, but handle gracefully
		debugPrintf("// [Checker] WARNING: ForwardReferenceType '%s' found during type substitution\n", typ.ClassName)
		// Return as-is for now - this indicates the forward reference wasn't properly resolved
		return typ

	case *types.ParameterizedForwardReferenceType:
		// Substitute type arguments in the parameterized forward reference
		newTypeArgs := make([]types.Type, len(typ.TypeArguments))
		for i, argType := range typ.TypeArguments {
			newTypeArgs[i] = c.substituteTypesWithVisited(argType, substitution, visited)
		}

		// Return a new parameterized forward reference with substituted type arguments
		return &types.ParameterizedForwardReferenceType{
			ClassName:     typ.ClassName,
			TypeArguments: newTypeArgs,
			Scope:         typ.Scope,
		}

	case *types.InstantiatedType:
		// `Promise<T>` inside a generic alias body: substitute the arguments
		newArgs := make([]types.Type, len(typ.TypeArguments))
		changed := false
		for i, arg := range typ.TypeArguments {
			newArgs[i] = c.substituteTypesWithVisited(arg, substitution, visited)
			if newArgs[i] != arg {
				changed = true
			}
		}
		if !changed {
			return typ
		}
		return types.NewInstantiatedType(typ.Generic, newArgs)

	case *types.GenericTypeAliasForwardReference:
		changed := false
		args := make([]types.Type, len(typ.TypeArguments))
		for k, arg := range typ.TypeArguments {
			if arg == nil {
				return typ
			}
			args[k] = c.substituteTypesWithVisited(arg, substitution, visited)
			changed = changed || args[k] != arg
		}
		ref := typ
		if changed {
			ref = &types.GenericTypeAliasForwardReference{AliasName: typ.AliasName, TypeArguments: args, Scope: typ.Scope}
		}
		if awaited := c.awaitedReference(ref); awaited != nil && !awaitsInference(ref) {
			return awaited
		}
		if !changed {
			return typ
		}
		return c.settleNoInfer(ref)
	case *types.ReadonlyType:
		inner := c.substituteTypesWithVisited(typ.InnerType, substitution, visited)
		if inner == typ.InnerType {
			return typ
		}
		return types.NewReadonlyType(inner)
	case *types.ArrayType:
		// Recursively substitute element type
		newElementType := c.substituteTypesWithVisited(typ.ElementType, substitution, visited)
		return &types.ArrayType{ElementType: newElementType}

	case *types.GenericType:
		// A generic method (`m<C>(f: () => C): K<A, B & C>` in interface
		// K<A, B>) takes the outer substitution in its body; its own
		// parameters shadow outer ones of the same name.
		body, isFunc := typ.Body.(*types.ObjectType)
		if !isFunc || typ.InstanceType != nil || !body.IsCallable() {
			return typ
		}
		if replacement, exists := visited[typ]; exists {
			return replacement
		}
		bodySubstitution, bodyVisited := substitution, visited
		if unshadowed, shadows := unshadowedNames(substitution, typ.TypeParameters); shadows {
			if len(unshadowed) == 0 {
				return typ
			}
			bodySubstitution, bodyVisited = unshadowed, make(map[types.Type]types.Type)
		}
		// Own parameters whose default names an outer one (Promise<T>'s
		// then<TResult1 = T>) are fresh copies with it substituted, which the
		// body then names. FIXME: constraints naming an outer parameter keep
		// it; freshening them too broke substitution memoization (tRPC hung).
		ownParams := typ.TypeParameters
		for i, tp := range typ.TypeParameters {
			if tp == nil || tp.Default == nil {
				continue
			}
			def := c.substituteTypesWithVisited(tp.Default, bodySubstitution, make(map[types.Type]types.Type))
			con := tp.Constraint
			if def == tp.Default {
				continue
			}
			if &ownParams[0] == &typ.TypeParameters[0] {
				ownParams = slices.Clone(typ.TypeParameters)
				bodySubstitution = maps.Clone(bodySubstitution)
				bodyVisited = make(map[types.Type]types.Type)
			}
			fresh := *tp
			fresh.Default, fresh.Constraint = def, con
			ownParams[i] = &fresh
			bodySubstitution[tp.Name] = &types.TypeParameterType{Parameter: &fresh}
		}
		newBody := c.substituteTypesWithVisited(body, bodySubstitution, bodyVisited)
		if newBody == typ.Body {
			visited[typ] = typ
			return typ
		}
		result := &types.GenericType{Name: typ.Name, TypeParameters: ownParams, Body: newBody}
		visited[typ] = result
		return result

	case *types.ObjectType:
		if replacement, exists := visited[typ]; exists {
			return replacement
		}
		if typ.ClassMeta != nil && typ.ClassMeta.IsClassInstance && len(typ.GenericArgs) == 0 && typ.Instantiates == nil {
			// A non-generic class's instances are one nominal type
			// (QueryClient has #private members): never copied.
			visited[typ] = typ
			return typ
		}
		if _, bindsThis := substitution["this"]; bindsThis && typ.OwnsThis() {
			if inst, ok := c.reinstantiate(typ, substitution, visited); ok {
				visited[typ] = inst
				return inst
			}
		} else if c.instantiationUnchanged(typ, substitution, visited) {
			visited[typ] = typ
			return typ
		}
		if mentions, seen := c.objectMayMention(typ, substitution); !mentions {
			// Nothing to substitute: keep the object rather than deep-copy
			// it (instantiating zod's aliases copied whole class types).
			// The walk that found no mention explored everything reachable
			// from every object it entered, so substitution keeps those too:
			// asking again per object rewalked (and materialized) the same
			// graph, quadratic on playwright's types with @types/node.
			for kept := range seen {
				if _, done := visited[kept]; !done {
					visited[kept] = kept
				}
			}
			return typ
		}
		if typ.FilledInPlace() {
			// A class its declaration fills in later, in place: keep the
			// reference, a copy would stay empty.
			return typ
		}

		// The copy's members are substituted when first read: most members
		// of most instantiations (a method's parameter types in a .d.ts) are
		// never read.
		result := &types.ObjectType{
			PropertyDocs:       typ.PropertyDocs,
			Doc:                typ.Doc,
			IsReflectIntrinsic: typ.IsReflectIntrinsic,
			IsInterface:        typ.IsInterface,
		}
		visited[typ] = result
		typ.CopyDisplay(result, func(a types.Type) types.Type { return c.substituteTypesWithVisited(a, substitution, visited) })
		if typ.ClassMeta != nil {
			// A full copy: SourceClassName and the inheritance fields drive
			// protected/private access checks on an instantiated generic class (#613).
			meta := *typ.ClassMeta
			result.ClassMeta = &meta
		}
		if c.closedInstantiation(typ, substitution) {
			result.Instantiates = typ.Instantiates
			result.ClosedInstance = true
			if g := typ.Instantiates; g.AwaitsBases() {
				// typ lacks the members of g's bases, and so will its copy.
				c.instCache.refilled[g] = append(c.instCache.refilled[g], result)
			}
		}
		c.substituteMembersLazily(typ, result, substitution, visited)
		return result

	case *types.UnionType:
		// Recursively substitute union member types
		newTypes := make([]types.Type, len(typ.Types))
		for i, memberType := range typ.Types {
			newTypes[i] = c.substituteTypesWithVisited(memberType, substitution, visited)
		}
		return types.NewUnionType(newTypes...)

	case *types.IntersectionType:
		// Recursively substitute intersection member types
		newTypes := make([]types.Type, len(typ.Types))
		for i, memberType := range typ.Types {
			newTypes[i] = c.substituteTypesWithVisited(memberType, substitution, visited)
		}
		return types.NewIntersectionType(newTypes...)

	case *types.TupleType:
		if typ.Variadic != nil {
			return typ.MapVariadic(func(e types.Type) types.Type { return c.substituteTypesWithVisited(e, substitution, visited) }, c.resolveSpread)
		}
		// Recursively substitute tuple element types
		newElementTypes := make([]types.Type, len(typ.ElementTypes))
		for i, elementType := range typ.ElementTypes {
			newElementTypes[i] = c.substituteTypesWithVisited(elementType, substitution, visited)
		}
		var newRest types.Type
		if typ.RestElementType != nil {
			newRest = c.substituteTypesWithVisited(typ.RestElementType, substitution, visited)
		}
		trailing := types.MapTypes(typ.Trailing, func(e types.Type) types.Type {
			return c.substituteTypesWithVisited(e, substitution, visited)
		})
		// [H, ...T] with T a tuple spreads its elements.
		if spread, ok := newRest.(*types.TupleType); ok {
			flags := make([]bool, len(newElementTypes), len(newElementTypes)+len(spread.ElementTypes))
			copy(flags, typ.OptionalElements)
			for i, e := range spread.ElementTypes {
				newElementTypes = append(newElementTypes, e)
				flags = append(flags, i < len(spread.OptionalElements) && spread.OptionalElements[i])
			}
			if spread.RestElementType == nil {
				// [...[A, B], C] has no rest left for C to follow.
				newElementTypes = append(newElementTypes, trailing...)
				flags = append(flags, make([]bool, len(trailing))...)
				trailing = nil
			}
			return &types.TupleType{ElementTypes: newElementTypes, OptionalElements: flags, RestElementType: spread.RestElementType, Trailing: trailing}
		}
		return &types.TupleType{ElementTypes: newElementTypes, OptionalElements: typ.OptionalElements, RestElementType: newRest, Trailing: trailing}

	case *types.MappedType:
		// A homomorphic mapped type over an array or tuple maps its elements.
		if mapped := c.mapHomomorphicOverArray(typ, substitution, visited); mapped != nil {
			return mapped
		}
		if mapped := c.distributeHomomorphicMapped(typ, substitution, visited); mapped != nil {
			return mapped
		}
		// Recursively substitute types in mapped type
		var newConstraintType types.Type
		if keyof, ok := typ.ConstraintType.(*types.KeyofType); ok {
			// Keep `keyof T` unevaluated once T is an object: the mapped type
			// is homomorphic and expansion copies T's `?` / readonly
			// modifiers, which the evaluated key union would lose (#638).
			operand := c.substituteTypesWithVisited(keyof.OperandType, substitution, visited)
			if _, isObj := c.structuralObject(operand); isObj {
				newConstraintType = &types.KeyofType{OperandType: operand}
			} else {
				newConstraintType = c.computeKeyofType(operand)
			}
		} else {
			newConstraintType = c.substituteTypesWithVisited(typ.ConstraintType, substitution, visited)
		}
		// The value means the mapped type's own key, not an outer one. A
		// substituted type that mentions a parameter of the key's name would
		// be captured by it (Readonly<P> in React's Component<P>: T := P
		// makes `T[P]` read `P[P]`), so the key is renamed first.
		keyName, valueType, nameType := typ.TypeParameter, typ.ValueType, typ.NameType
		if mappedKeyCaptures(substitution, keyName, valueType) || nameType != nil && mappedKeyCaptures(substitution, keyName, nameType) {
			fresh := fmt.Sprintf("%s_%d", keyName, len(substitution))
			renamed := &types.TypeParameterType{Parameter: &types.TypeParameter{Name: fresh, Constraint: types.Any}}
			valueType = c.substituteTypesWithVisited(valueType, map[string]types.Type{keyName: renamed}, make(map[types.Type]types.Type))
			if nameType != nil {
				nameType = c.substituteTypesWithVisited(nameType, map[string]types.Type{keyName: renamed}, make(map[types.Type]types.Type))
			}
			keyName = fresh
		}
		newValueType := valueType
		if unshadowed, shadows := unshadowedNames(substitution, []*types.TypeParameter{{Name: keyName}}); !shadows {
			newValueType = c.substituteTypesWithVisited(valueType, substitution, visited)
			if nameType != nil {
				nameType = c.substituteTypesWithVisited(nameType, substitution, visited)
			}
		} else if len(unshadowed) > 0 {
			newValueType = c.substituteTypesWithVisited(valueType, unshadowed, make(map[types.Type]types.Type))
			if nameType != nil {
				nameType = c.substituteTypesWithVisited(nameType, unshadowed, make(map[types.Type]types.Type))
			}
		}

		var newModifiers types.Type
		if typ.ModifiersType != nil {
			newModifiers = c.substituteTypesWithVisited(typ.ModifiersType, substitution, visited)
		}
		return &types.MappedType{
			TypeParameter:    keyName,
			ConstraintType:   newConstraintType,
			ValueType:        newValueType,
			NameType:         nameType,
			OptionalModifier: typ.OptionalModifier,
			ReadonlyModifier: typ.ReadonlyModifier,
			ModifiersType:    newModifiers,
		}

	case *types.KeyofType:
		// Substitute the operand type
		newOperandType := c.substituteTypesWithVisited(typ.OperandType, substitution, visited)
		if q, deferred := c.resolveTypeofTypeIfNeeded(newOperandType).(*types.TypeofType); deferred {
			// `ValueOf<typeof X>` in an alias hoisted before X is typed:
			// keyof X once it is, not keyof of nothing.
			return &types.KeyofType{OperandType: q}
		}
		// Compute the keyof type after substitution
		return c.computeKeyofType(newOperandType)

	case *types.IndexedAccessType:
		// Substitute both object and index types
		newObjectType := c.substituteTypesWithVisited(typ.ObjectType, substitution, visited)
		newIndexType := c.substituteTypesWithVisited(typ.IndexType, substitution, visited)
		// Once both sides are concrete, T[K] is just a property type, also for
		// a mapped object or a union key (`{ [k in keyof T]: ... }[keyof T]`).
		_, objIsParam := newObjectType.(*types.TypeParameterType)
		_, idxIsParam := newIndexType.(*types.TypeParameterType)
		_, objIsQuery := c.resolveTypeofTypeIfNeeded(newObjectType).(*types.TypeofType)
		if !objIsParam && !idxIsParam && !objIsQuery {
			if resolved := c.instantiatedIndexedAccess(newObjectType, newIndexType); resolved != nil {
				return resolved
			}
		}
		return &types.IndexedAccessType{
			ObjectType: newObjectType,
			IndexType:  newIndexType,
		}

	case *types.ConditionalType:
		if d := typ.Distributed; d != nil {
			return c.substituteTypes(d.Root, c.mergeOuterSubstitution(d.Args, substitution))
		}
		if distributed, ok := c.distributeConditional(typ, substitution); ok {
			return distributed
		}
		distribution := c.distribute(typ, substitution)
		// Substitute check type and false type
		newCheckType := c.substituteTypesWithVisited(typ.CheckType, substitution, visited)
		newFalseType := c.substituteTypesWithVisited(typ.FalseType, substitution, visited)
		// Its own `infer X` shadows an enclosing conditional's X being
		// substituted (a recursive alias expanded in a true branch).
		if shadowed := shadowOwnInfers(typ.ExtendsType, substitution); shadowed != nil {
			substitution, visited = shadowed, make(map[types.Type]types.Type)
		}

		// For extends type, don't substitute infer types - they should remain as inference placeholders
		newExtendsType := c.substituteTypesPreservingInferVisited(typ.ExtendsType, substitution, visited)

		// For true type, don't substitute infer types - they will be replaced by inference results
		newTrueType := c.substituteTypesPreservingInferVisited(typ.TrueType, substitution, visited)

		// Try to compute the result with substituted types
		debugPrintf("// [SubstituteTypes] About to compute conditional type...\n")
		resolvedType := c.computeInstantiated(typ, newCheckType, newExtendsType, newTrueType, newFalseType)
		if resolvedType != nil {
			if checkerDebug {
				debugPrintf("// [SubstituteTypes] Conditional type resolved to: %s\n", resolvedType.String())
			}
			return resolvedType
		}
		debugPrintf("// [SubstituteTypes] Conditional type computation returned nil, keeping conditional type\n")

		// Return the conditional type with substituted parts
		return &types.ConditionalType{
			CheckType:   newCheckType,
			ExtendsType: newExtendsType,
			TrueType:    newTrueType,
			FalseType:   newFalseType,
			Distributed: distribution,
		}

	case *types.StringMappingType:
		return types.NewStringMappingType(typ.Kind, c.substituteTypesWithVisited(typ.Type, substitution, visited))

	case *types.TemplateLiteralType:
		return c.mapTemplateHoles(typ, func(t types.Type) types.Type {
			return c.substituteTypesWithVisited(t, substitution, visited)
		})

	default:
		// For primitive types and other types that don't contain type parameters,
		// return as-is
		return typ
	}
}

// resolveKeyofTypeExpression resolves a keyof type expression to a union of string literals
func (c *Checker) resolveKeyofTypeExpression(node *parser.KeyofTypeExpression) types.Type {
	if node.Type == nil {
		c.addError(node, "keyof expression missing operand type")
		return nil
	}

	operandType := c.resolveTypeAnnotation(node.Type)
	if operandType == nil {
		// Error already reported by resolveTypeAnnotation
		return nil
	}

	if _, ok := operandType.(*types.TypeofType); ok {
		// `type K = keyof typeof C` hoisted above `const C = {...}`: keyed
		// once C has a type (resolveTypeofInType), not never now.
		return &types.KeyofType{OperandType: operandType}
	}
	// Compute the actual keyof type by extracting keys from the operand type
	return c.computeKeyofType(operandType)
}

// resolveTypeofImport resolves `typeof import("x").a.b`: the module namespace
// object, then its members.
func (c *Checker) resolveTypeofImport(node *parser.TypeofTypeExpression) types.Type {
	ns := c.importTypeNamespace(node.Import)
	if ns == nil {
		return types.Any
	}
	var t types.Type = ns.ValueShape
	for _, name := range node.Path {
		member := c.getPropertyTypeFromType(t, name, false)
		if member == nil {
			c.addErrorWithCode(node, errors.TS2339, fmt.Sprintf("Property '%s' does not exist on type '%s'.", name, t.String()))
			return types.Any
		}
		t = member
	}
	return t
}

// resolveTypeofTypeExpression resolves a typeof type expression to the type of a variable.
// Handles both simple names ('typeof x') and dotted paths ('typeof M2.Point').
func (c *Checker) resolveTypeofTypeExpression(node *parser.TypeofTypeExpression) types.Type {
	if node.Import != nil {
		return c.resolveTypeofImport(node)
	}
	path := node.Path
	if len(path) == 0 {
		path = []string{node.Identifier}
	}
	debugPrintf("// [Checker resolveTypeofType] Resolving typeof %v\n", path)

	if len(path) == 0 || path[0] == "" {
		c.addError(node, "typeof expression missing identifier")
		return nil
	}

	if path[0] == "this" {
		return c.resolveTypeofThisPath(node, path)
	}

	// Resolve the first segment from the environment.
	c.inferPendingForTypeof(path[0])
	varType, _, found := c.env.Resolve(path[0])
	if found {
		if c.isBuiltinGlobalThis(path[0], varType) {
			varType = c.globalThisType()
		}
		varType = c.checkNamespaceUsedAsValue(&parser.Identifier{Token: node.Token, Value: path[0]}, varType)
		if len(path) == 1 {
			if c.awaitsReturn(varType) {
				c.deferredQueries = true
				return &types.TypeofType{Identifier: node.Identifier, Scope: c.env}
			}
			varType = c.settleReturn(varType, false)
		}
	}
	if !found {
		if len(path) == 1 {
			c.unresolvedTypeofNodes = append(c.unresolvedTypeofNodes, node)
			c.unresolvedTypeofTypeOnly = append(c.unresolvedTypeofTypeOnly, c.isTypeOnlyName(node.Identifier))
			c.unresolvedTypeofEnvs = append(c.unresolvedTypeofEnvs, c.env)
			c.deferredQueries = true
			return &types.TypeofType{Identifier: node.Identifier, Scope: c.env}
		}
		// Not declared yet (a hoisted annotation): resolve it later.
		c.unresolvedTypeofNodes = append(c.unresolvedTypeofNodes, node)
		c.unresolvedTypeofTypeOnly = append(c.unresolvedTypeofTypeOnly, false)
		c.unresolvedTypeofEnvs = append(c.unresolvedTypeofEnvs, c.env)
		c.deferredQueries = true
		return &types.TypeofType{Identifier: path[0], Path: path, Scope: c.env}
	}

	varType, ok := c.walkTypeofPath(node, path, varType)
	if !ok {
		return nil
	}
	if len(path) > 1 {
		// `typeof x.p` where a guard narrowed x.p.
		if narrowed := typeOfRefIn(c.env, strings.Join(path, ".")); narrowed != nil && !isNarrowingMarker(narrowed) {
			varType = narrowed
		}
	}

	debugPrintf("// [Checker resolveTypeofType] Found type for '%v': %T\n", path, varType)
	return varType
}

// resolveTypeofThisPath checks `typeof this.a.b` the way tsc does: as the
// expression `this.a.b` at the annotation's position, so the current this
// type, its narrowing and the usual access errors all apply.
func (c *Checker) resolveTypeofThisPath(node *parser.TypeofTypeExpression, path []string) types.Type {
	this := &parser.ThisExpression{Token: node.Token}
	saved := c.typeQueryThis
	c.typeQueryThis = this
	defer func() { c.typeQueryThis = saved }()
	var expr parser.Expression = this
	for _, seg := range path[1:] {
		expr = &parser.MemberExpression{Token: node.Token, Object: expr, Property: &parser.Identifier{Token: node.Token, Value: seg}}
	}
	c.visit(expr)
	if t := expr.GetComputedType(); t != nil {
		return t
	}
	return types.Any
}

// resolveTypeofTypeIfNeeded resolves a TypeofType forward reference if needed
func (c *Checker) resolveTypeofTypeIfNeeded(t types.Type) types.Type {
	if typeofType, ok := t.(*types.TypeofType); ok {
		debugPrintf("// [Checker resolveTypeofTypeIfNeeded] Resolving forward reference for typeof %s\n", typeofType.Identifier)

		// Look up the identifier where the query was written.
		env := c.env
		if scope, ok := typeofType.Scope.(*Environment); ok && scope != nil {
			env = scope
		}
		c.inferPendingForTypeof(typeofType.Identifier)
		varType, _, found := env.Resolve(typeofType.Identifier)
		if found && varType == types.Any {
			if owner := env.definingScope(typeofType.Identifier); owner != nil && owner.inferPending != nil {
				owner.inferPending(typeofType.Identifier)
				varType, _, found = env.Resolve(typeofType.Identifier)
			}
		}
		if found {
			if c.isBuiltinGlobalThis(typeofType.Identifier, varType) {
				varType = c.globalThisType()
			}
			debugPrintf("// [Checker resolveTypeofTypeIfNeeded] Successfully resolved typeof %s to %T\n", typeofType.Identifier, varType)
			if len(typeofType.Path) > 1 {
				walked, ok := c.speculativeTypeofPath(typeofType.Path, varType)
				if !ok {
					return typeofType
				}
				return walked
			}
			if c.awaitsReturn(varType) {
				return typeofType
			}
			return c.settleReturn(varType, false)
		} else {
			debugPrintf("// [Checker resolveTypeofTypeIfNeeded] Still cannot resolve typeof %s, keeping forward reference\n", typeofType.Identifier)
			// Keep the forward reference for now
			return typeofType
		}
	}
	// Not a TypeofType, return as-is
	return c.resolveDeferredTypeofIndex(t, false)
}

// settleAliasTypeofs resolves the `typeof` queries an alias declared before
// their values were typed still holds, alone or as union members (trpc's
// `const X = 0; type X = typeof X;` and a union of such aliases).
func (c *Checker) settleAliasTypeofs(t types.Type) types.Type {
	switch tt := t.(type) {
	case *types.TypeofType:
		return c.resolveTypeofTypeIfNeeded(t)
	case *types.KeyofType:
		// `keyof typeof X` kept deferred by an instantiation (ValueOf<typeof X>).
		if q, ok := tt.OperandType.(*types.TypeofType); ok {
			if r := c.resolveTypeofTypeIfNeeded(q); r != q && r != types.Any {
				return c.computeKeyofType(r)
			}
		}
	case *types.IndexedAccessType:
		if _, ok := tt.ObjectType.(*types.TypeofType); ok {
			obj := c.settleAliasTypeofs(tt.ObjectType)
			idx := c.settleAliasTypeofs(tt.IndexType)
			if _, still := obj.(*types.TypeofType); !still && obj != types.Any {
				if r := c.computeIndexedAccessType(obj, idx); r != nil {
					return r
				}
			}
		}
	case *types.ConditionalType:
		if c.deferredQueries {
			return (&querySettler{c: c}).settle(t, 0)
		}
	case *types.UnionType:
		var members []types.Type
		for i, m := range tt.Types {
			if _, ok := m.(*types.TypeofType); !ok {
				continue
			}
			r := c.resolveTypeofTypeIfNeeded(m)
			if r == m {
				continue
			}
			if members == nil {
				members = append([]types.Type(nil), tt.Types...)
			}
			members[i] = r
		}
		if members != nil {
			return types.NewUnionType(members...)
		}
	}
	return t
}

// resolveDeferredTypeofIndex resolves `(typeof X)[K]`, alone or in a union,
// that was written before X had a type (a hoisted signature or type alias)
// and so was left as an IndexedAccessType (#638).
//
// With anyIsFinal, a `typeof X` that still resolves to any (X read from a
// hoisted function body before its initializer was checked) indexes to any;
// otherwise it stays deferred so a later use can see X's real type.
func (c *Checker) resolveDeferredTypeofIndex(t types.Type, anyIsFinal bool) types.Type {
	switch tt := t.(type) {
	case *types.IndexedAccessType:
		if _, ok := tt.ObjectType.(*types.IndexedAccessType); ok {
			// (typeof messages)["en"]["hello"]
			if object := c.resolveDeferredTypeofIndex(tt.ObjectType, anyIsFinal); object != tt.ObjectType {
				if resolved := c.computeIndexedAccessType(object, c.settleAliasTypeofs(tt.IndexType)); resolved != nil {
					return resolved
				}
			}
		}
		if _, ok := tt.ObjectType.(*types.TypeofType); ok {
			if resolved := c.computeIndexedAccessType(tt.ObjectType, tt.IndexType); resolved != nil {
				return resolved
			}
			if object := c.resolveTypeofTypeIfNeeded(tt.ObjectType); object != tt.ObjectType && object != types.Any {
				// The index may be a deferred `keyof typeof X` too.
				if resolved := c.computeIndexedAccessType(object, c.settleAliasTypeofs(tt.IndexType)); resolved != nil {
					return resolved
				}
			}
			if anyIsFinal && c.resolveTypeofTypeIfNeeded(tt.ObjectType) == types.Any {
				return types.Any
			}
		}
	case *types.UnionType:
		changed := false
		members := make([]types.Type, len(tt.Types))
		for i, m := range tt.Types {
			members[i] = c.resolveDeferredTypeofIndex(m, anyIsFinal)
			changed = changed || members[i] != m
		}
		if changed {
			return types.NewUnionType(members...)
		}
	}
	return t
}

// resolveInferTypeExpression resolves an infer type expression
func (c *Checker) resolveInferTypeExpression(node *parser.InferTypeExpression) types.Type {
	if node.TypeParameter == "" {
		c.addError(node, "infer expression missing type parameter")
		return nil
	}

	// The placeholder the conditional's infer scope binds (withInferScope),
	// so what is learnt about it here (an implied constraint) holds where
	// the true branch names it.
	var it *types.InferType
	if t, ok := c.env.ResolveType(node.TypeParameter); ok {
		it, _ = t.(*types.InferType)
	}
	if it == nil {
		// Create an InferType that represents the inferred type placeholder
		// The actual inference happens during conditional type resolution
		it = &types.InferType{TypeParameter: node.TypeParameter}
	}
	if node.Constraint != nil && it.Extends == nil {
		if constraint := c.resolveTypeAnnotation(node.Constraint); constraint != nil {
			it.Extends = constraint
			if it.Constraint == nil {
				it.Constraint = constraint
			}
		}
	}
	return it
}

// computeKeyofType computes the keyof type for a given type
func (c *Checker) computeKeyofType(operandType types.Type) types.Type {
	switch typ := operandType.(type) {
	case *types.TypeofType:
		// `keyof typeof handlers` before handlers has a type.
		if settled := c.resolveTypeofTypeIfNeeded(typ); settled != nil && !isTypeofType(settled) {
			return c.computeKeyofType(settled)
		}
		return &types.KeyofType{OperandType: typ}
	case *types.InferType:
		// keyof P of an enclosing conditional's `infer P` waits for P.
		return &types.KeyofType{OperandType: typ}
	case *types.EnumType:
		// keyof typeof E: the member names.
		var keys []types.Type
		for _, name := range typ.OrderedMemberNames() {
			keys = append(keys, &types.LiteralType{Value: vm.String(name)})
		}
		switch len(keys) {
		case 0:
			return types.Never
		case 1:
			return keys[0]
		}
		return types.NewUnionType(keys...)
	case *types.ObjectType:
		// Property names as string literals, in declaration order, then
		// inherited ones; a string index signature adds string | number.
		if typ.Incomplete() {
			return &types.KeyofType{OperandType: typ}
		}
		var keyTypes []types.Type
		seen := map[string]bool{}
		add := func(name string) {
			if strings.HasPrefix(name, "#") {
				return // private names are not keys
			}
			if !seen[name] {
				seen[name] = true
				keyTypes = append(keyTypes, typ.KeyType(name))
			}
		}
		for _, name := range typ.PropertyNames() {
			add(name)
		}
		if len(typ.Bases()) > 0 {
			inherited := typ.GetEffectiveProperties()
			names := make([]string, 0, len(inherited))
			for name := range inherited {
				names = append(names, name)
			}
			sort.Strings(names)
			for _, name := range names {
				add(name)
			}
		}
		for _, sig := range typ.IndexSigs() {
			if sig == nil {
				continue
			}
			switch sig.KeyType {
			case types.String:
				keyTypes = append(keyTypes, types.String, types.Number)
			case types.Number:
				keyTypes = append(keyTypes, types.Number)
			}
		}
		if len(keyTypes) == 0 {
			return types.Never
		}
		if len(keyTypes) == 1 {
			return keyTypes[0]
		}
		return types.NewUnionType(keyTypes...)

	case *types.MappedType:
		// keyof { [P in K]: X } is K; expand first so `keyof T` constraints
		// that are concrete by now resolve.
		if expanded := c.expandMappedType(typ); expanded != nil {
			if obj, ok := expanded.(*types.ObjectType); ok {
				return c.computeKeyofType(obj)
			}
		}
		if typ.ConstraintType != nil && typ.NameType == nil {
			return typ.ConstraintType
		}
		return &types.KeyofType{OperandType: operandType}

	case *types.IntersectionType:
		// keyof (A & B) = keyof A | keyof B
		var keys []types.Type
		for _, member := range typ.Types {
			k := c.computeKeyofType(member)
			if _, deferred := k.(*types.KeyofType); deferred {
				return &types.KeyofType{OperandType: operandType}
			}
			if k != types.Never {
				keys = append(keys, k)
			}
		}
		if len(keys) == 0 {
			return types.Never
		}
		return types.NewUnionType(keys...)

	case *types.UnionType:
		// keyof (A | B) = the keys A and B share
		var common []types.Type
		for i, member := range typ.Types {
			k := c.computeKeyofType(member)
			if _, deferred := k.(*types.KeyofType); deferred {
				return &types.KeyofType{OperandType: operandType}
			}
			if i == 0 {
				common = keyMembers(k)
				continue
			}
			mine := keyMembers(k)
			var kept []types.Type
			for _, ck := range common {
				for _, mk := range mine {
					if ck.Equals(mk) || (mk == types.String && isStringLiteral(ck)) {
						kept = append(kept, ck)
						break
					}
				}
			}
			common = kept
		}
		if len(common) == 0 {
			return types.Never
		}
		return types.NewUnionType(common...)

	default:
		// Handle special cases
		if operandType == types.Any {
			// keyof any is every property key.
			return types.NewUnionType(types.String, types.Number, types.Symbol)
		}
		switch operandType.(type) {
		case *types.TypeParameterType, *types.ForwardReferenceType,
			*types.TypeAliasForwardReference, *types.GenericTypeAliasForwardReference,
			*types.ParameterizedForwardReferenceType, *types.InstantiatedType,
			*types.ConditionalType, *types.IndexedAccessType:
			// Generic or unresolved operands may gain concrete properties during
			// substitution. Preserve keyof so mapped types like
			// { [P in keyof T]: T[P] } can expand after T is instantiated.
			return &types.KeyofType{OperandType: operandType}
		}
		return c.builtinKeyof(operandType)
	}
}

func isTypeofType(t types.Type) bool {
	_, ok := t.(*types.TypeofType)
	return ok
}

// keyMembers lists a keyof result's members.
func keyMembers(k types.Type) []types.Type {
	if u, ok := k.(*types.UnionType); ok {
		return u.Types
	}
	if k == types.Never {
		return nil
	}
	return []types.Type{k}
}

func isStringLiteral(t types.Type) bool {
	lit, ok := t.(*types.LiteralType)
	return ok && lit.Value.Type() == vm.TypeString
}

// resolveTypePredicateExpression resolves a type predicate expression to a TypePredicateType
func (c *Checker) resolveTypePredicateExpression(node *parser.TypePredicateExpression) types.Type {
	if node.Parameter == nil {
		c.addError(node, "type predicate missing parameter name")
		return nil
	}

	if node.Type == nil {
		c.addError(node, "type predicate missing type")
		return nil
	}

	predicateType := c.resolveTypeAnnotation(node.Type)
	if predicateType == nil {
		// Error already reported by resolveTypeAnnotation
		return nil
	}

	return &types.TypePredicateType{
		ParameterName: node.Parameter.Value,
		Type:          predicateType,
		Asserts:       node.Asserts,
	}
}

// resolveMappedTypeExpression resolves a mapped type expression to a MappedType
func (c *Checker) resolveMappedTypeExpression(node *parser.MappedTypeExpression) types.Type {
	if node.TypeParameter == nil {
		c.addError(node, "mapped type missing type parameter")
		return nil
	}

	if node.ConstraintType == nil {
		c.addError(node, "mapped type missing constraint type")
		return nil
	}

	if node.ValueType == nil {
		c.addError(node, "mapped type missing value type")
		return nil
	}

	// Resolve constraint type (the type being iterated over)
	constraintType := c.resolveTypeAnnotation(node.ConstraintType)
	if constraintType == nil {
		// Error already reported by resolveTypeAnnotation
		return nil
	}

	// Create a temporary environment with the type parameter in scope
	// This allows expressions like T[P] to resolve P correctly
	originalEnv := c.env
	tempEnv := NewEnclosedEnvironment(c.env)

	// Add the type parameter to the temporary environment
	// For now, we'll represent it as a type parameter type
	typeParam := &types.TypeParameter{
		Name:       node.TypeParameter.Value,
		Constraint: constraintType, // The constraint is what P extends/iterates over
		Default:    nil,            // Mapped types don't have defaults
	}
	tempEnv.DefineTypeParameter(node.TypeParameter.Value, typeParam)

	// Switch to the temporary environment for resolving the value type
	c.env = tempEnv
	var nameType types.Type
	if node.NameType != nil {
		nameType = c.resolveTypeAnnotation(node.NameType)
	}
	valueType := c.resolveTypeAnnotation(node.ValueType)
	c.env = originalEnv // Restore original environment

	if valueType == nil {
		// Error already reported by resolveTypeAnnotation
		return nil
	}

	// `[k in keyof X]` over a concrete X is homomorphic: X's members keep
	// their `?` and `readonly` (zod's flatten over addQuestionMarks), so the
	// constraint stays `keyof X` for the expansion to see X.
	mappedConstraint := constraintType
	if keyofNode, ok := node.ConstraintType.(*parser.KeyofTypeExpression); ok {
		if operand := c.resolveTypeAnnotation(keyofNode.Type); operand != nil {
			if _, ok := c.structuralObject(operand); ok {
				mappedConstraint = &types.KeyofType{OperandType: operand}
			}
		}
	}

	// `[k in K]` with K constrained to `keyof X` copies X's modifiers once
	// K is substituted (Pick).
	var modifiers types.Type
	if tp, ok := constraintType.(*types.TypeParameterType); ok && tp.Parameter != nil {
		if keyof, ok := tp.Parameter.Constraint.(*types.KeyofType); ok {
			modifiers = keyof.OperandType
		}
	}

	return &types.MappedType{
		TypeParameter:    node.TypeParameter.Value,
		ConstraintType:   mappedConstraint,
		ValueType:        valueType,
		NameType:         nameType,
		ReadonlyModifier: node.ReadonlyModifier,
		OptionalModifier: node.OptionalModifier,
		ModifiersType:    modifiers,
	}
}

// resolveIndexedAccessTypeExpression resolves indexed access types like T[K]
func (c *Checker) resolveIndexedAccessTypeExpression(node *parser.IndexedAccessTypeExpression) types.Type {
	if node.ObjectType == nil {
		c.addError(node, "indexed access type missing object type")
		return nil
	}

	if node.IndexType == nil {
		c.addError(node, "indexed access type missing index type")
		return nil
	}

	// Resolve the object type being indexed into
	objectType := c.resolveTypeAnnotation(node.ObjectType)
	if objectType == nil {
		// Error already reported by resolveTypeAnnotation
		return nil
	}

	// Resolve the index type used for accessing
	indexType := c.resolveTypeAnnotation(node.IndexType)
	if indexType == nil {
		// Error already reported by resolveTypeAnnotation
		return nil
	}

	// Try to compute the result if possible
	resolvedType := c.computeIndexedAccessType(objectType, indexType)
	if resolvedType != nil {
		return resolvedType
	}
	c.checkIndexedAccessKeyExists(node.IndexType, objectType, indexType)

	// If we can't resolve it now, return an IndexedAccessType for later resolution
	return &types.IndexedAccessType{
		ObjectType: objectType,
		IndexType:  indexType,
	}
}

// resolveConditionalTypeExpression resolves a conditional type expression to a ConditionalType
func (c *Checker) resolveConditionalTypeExpression(node *parser.ConditionalTypeExpression) types.Type {
	if node.CheckType == nil {
		c.addError(node, "conditional type missing check type")
		return nil
	}

	if node.ExtendsType == nil {
		c.addError(node, "conditional type missing extends type")
		return nil
	}

	if node.TrueType == nil {
		c.addError(node, "conditional type missing true type")
		return nil
	}

	if node.FalseType == nil {
		c.addError(node, "conditional type missing false type")
		return nil
	}

	// Resolve all component types
	checkType := c.resolveTypeAnnotation(node.CheckType)
	if checkType == nil {
		// Error already reported by resolveTypeAnnotation
		return nil
	}

	// The extends clause is resolved in the infer scope too, so `infer X`
	// there is the placeholder the true branch names X by.
	var extendsType, trueType types.Type
	outer := c.inferNames
	c.withInferScope(node.ExtendsType, func() {
		extendsType = c.resolveExtendsClause(node.ExtendsType, outer)
		if extendsType == nil {
			return
		}
		c.withTrueBranchConstraint(checkType, extendsType, func() {
			trueType = c.resolveTypeAnnotation(node.TrueType)
		})
	})
	if extendsType == nil {
		// Error already reported by resolveTypeAnnotation
		return nil
	}
	if trueType == nil {
		// Error already reported by resolveTypeAnnotation
		return nil
	}

	falseType := c.resolveTypeAnnotation(node.FalseType)
	if falseType == nil {
		// Error already reported by resolveTypeAnnotation
		return nil
	}

	// Always return a ConditionalType for later resolution/substitution
	// The computation will happen during type substitution when generics are instantiated
	return &types.ConditionalType{
		CheckType:   checkType,
		ExtendsType: extendsType,
		TrueType:    trueType,
		FalseType:   falseType,
	}
}

// distributeConditional instantiates a distributive conditional type, one
// whose check type is a naked type parameter, with that parameter bound to
// a union or never: each member instantiates the conditional on its own and
// the results are unioned (`{ w: A } | { w: B }` for W<A | B>), and never
// gives never.
func (c *Checker) distributeConditional(cond *types.ConditionalType, substitution map[string]types.Type) (types.Type, bool) {
	tp, ok := cond.CheckType.(*types.TypeParameterType)
	if !ok || tp.Parameter == nil {
		return nil, false
	}
	arg, ok := substitution[tp.Parameter.Name]
	if !ok {
		return nil, false
	}
	if arg == types.Never {
		return types.Never, true
	}
	union, ok := arg.(*types.UnionType)
	if !ok {
		return nil, false
	}
	results := make([]types.Type, 0, len(union.Types))
	memberSubstitution := maps.Clone(substitution)
	for _, member := range union.Types {
		memberSubstitution[tp.Parameter.Name] = member
		if r := c.substituteTypesWithVisited(cond, memberSubstitution, make(map[types.Type]types.Type)); r != types.Never {
			results = append(results, c.expandConcreteMapped(r))
		}
	}
	if len(results) == 0 {
		return types.Never, true
	}
	return types.NewUnionType(results...), true
}

// indexedMappedConstraint is the constraint of a generic mapped type indexed
// by its own keys, `{ [K in keyof T]: X }[keyof T]`: X with K bound to the
// keys, and of a conditional X its branches (trpc's FilterKeys, `TObj[TKey]
// extends TFilter ? TKey : never`, which satisfies `keyof TObj`), as tsc's
// getConstraintOfIndexedAccess does.
func (c *Checker) indexedMappedConstraint(t types.Type) types.Type {
	ia, ok := t.(*types.IndexedAccessType)
	if !ok {
		return t
	}
	mt, ok := ia.ObjectType.(*types.MappedType)
	if !ok || mt.NameType != nil || mt.ConstraintType == nil || !mt.ConstraintType.Equals(ia.IndexType) {
		return t
	}
	value := c.substituteTypes(mt.ValueType, map[string]types.Type{mt.TypeParameter: ia.IndexType})
	if cond, ok := value.(*types.ConditionalType); ok {
		return types.NewUnionType(cond.TrueType, cond.FalseType)
	}
	return value
}

// expandConcreteMapped expands a mapped type whose keys are known by now
// (Omit<IncomingMessage, 'socket'> as a union member), which member lookups
// on a union do not do themselves.
func (c *Checker) expandConcreteMapped(t types.Type) types.Type {
	if mt, ok := t.(*types.MappedType); ok {
		if expanded, ok := c.expandMappedType(mt).(*types.ObjectType); ok {
			return expanded
		}
	}
	return t
}

// conditionWaits reports whether `check extends ext` cannot be decided before
// a type parameter in it is known.
func (c *Checker) conditionWaits(check, ext types.Type, depth int) bool {
	if len(inferNamesNear(ext, 0, nil, true, outerInfer)) > 0 {
		return true
	}
	if sideWaits(check, true) || sideWaits(ext, false) {
		return true
	}
	// `[keyof T] extends [never]` waits for T as `keyof T extends never`
	// does: tsc looks into two tuples of one length.
	ct, ok := check.(*types.TupleType)
	if !ok || ct.RestElementType != nil {
		return false
	}
	et, ok := ext.(*types.TupleType)
	if !ok || et.RestElementType != nil || len(ct.ElementTypes) != len(et.ElementTypes) {
		return false
	}
	for i := range ct.ElementTypes {
		if sideWaits(ct.ElementTypes[i], true) || sideWaits(et.ElementTypes[i], false) {
			return true
		}
		if ref, ok := ct.ElementTypes[i].(*types.GenericTypeAliasForwardReference); ok && c.aliasConditionWaits(ref, depth) {
			return true
		}
	}
	return false
}

// settleSide evaluates an indexed access on a side of a condition that waits
// for nothing: written over an interface that had no members yet (fastify's
// FastifySchema['response']), it was left as it was, and would compare as
// nothing in particular.
func (c *Checker) settleSide(side types.Type) types.Type {
	switch st := side.(type) {
	case *types.IndexedAccessType:
		return c.settleType(st)
	case *types.TupleType:
		for i, e := range st.ElementTypes {
			ia, ok := e.(*types.IndexedAccessType)
			if !ok {
				continue
			}
			if settled := c.settleType(ia); settled != e {
				cp := *st
				cp.ElementTypes = slices.Clone(st.ElementTypes)
				cp.ElementTypes[i] = settled
				st = &cp
			}
		}
		return st
	}
	return side
}

// aliasConditionWaits reports whether ref names a conditional type that cannot
// be decided yet. Its branches are not instantiated to find out, as in tsc: a
// recursive alias (`D<T> = T extends any[] ? D<X<T>> : { [K in keyof T]:
// Extract<D<T[K]>, U> }`) has further references in both of them, and
// expanding all of those never ends.
func (c *Checker) aliasConditionWaits(ref *types.GenericTypeAliasForwardReference, depth int) bool {
	if depth > maxAliasInstantiationDepth {
		return false
	}
	resolved, found := c.env.ResolveType(ref.AliasName)
	if ref.Scope != nil {
		if t, ok := ref.Scope(ref.AliasName); ok {
			resolved, found = t, true
		}
	}
	generic, ok := resolved.(*types.GenericType)
	if !found || !ok || len(ref.TypeArguments) > len(generic.TypeParameters) || slices.Contains(ref.TypeArguments, nil) {
		return false
	}
	body, ok := generic.Body.(*types.ConditionalType)
	if !ok {
		return false
	}
	args := make(map[string]types.Type, len(generic.TypeParameters))
	for i, p := range generic.TypeParameters {
		if i < len(ref.TypeArguments) {
			args[p.Name] = ref.TypeArguments[i]
		} else if p.Default != nil {
			args[p.Name] = c.substituteTypes(p.Default, args)
		} else {
			return false
		}
	}
	check := c.substituteTypes(body.CheckType, args)
	if inner, ok := check.(*types.GenericTypeAliasForwardReference); ok {
		return c.aliasConditionWaits(inner, depth+1)
	}
	return c.conditionWaits(check, c.substituteTypesPreservingInferVisited(body.ExtendsType, args, map[types.Type]types.Type{}), depth+1)
}

// computeConditionalType computes the result of a conditional type like T extends U ? X : Y
// Enhanced to handle infer types for type inference
func (c *Checker) computeConditionalType(checkType, extendsType, trueType, falseType types.Type) types.Type {
	return c.computeConditional(checkType, extendsType, trueType, falseType, true)
}

// computeInstantiated is computeConditionalType for ct, whose parts were
// instantiated as check, extends, whenTrue and whenFalse. `T["k"] extends U`
// does not distribute over the union T["k"] turns out to be: only a naked
// type parameter does, and one replaced by T["k"] left ct a Distribution.
func (c *Checker) computeInstantiated(ct *types.ConditionalType, check, extends, whenTrue, whenFalse types.Type) types.Type {
	_, access := ct.CheckType.(*types.IndexedAccessType)
	return c.computeConditional(check, extends, whenTrue, whenFalse, !access || ct.Distributed != nil)
}

func (c *Checker) computeConditional(checkType, extendsType, trueType, falseType types.Type, distributive bool) types.Type {
	defer c.suspendIndexedConstraint()()
	checkType, extendsType = types.Unwrap(checkType), types.Unwrap(extendsType)
	if checkType == nil || extendsType == nil || trueType == nil || falseType == nil {
		return nil // a part failed to resolve: nothing to decide
	}
	debugPrintf("// [ConditionalType] === STARTING CONDITIONAL TYPE COMPUTATION ===\n")
	if checkerDebug {
		debugPrintf("// [ConditionalType] CheckType: %s (Go type: %T)\n", checkType.String(), checkType)
	}
	if checkerDebug {
		debugPrintf("// [ConditionalType] ExtendsType: %s (Go type: %T)\n", extendsType.String(), extendsType)
	}
	if checkerDebug {
		debugPrintf("// [ConditionalType] TrueType: %s (Go type: %T)\n", trueType.String(), trueType)
	}
	if checkerDebug {
		debugPrintf("// [ConditionalType] FalseType: %s (Go type: %T)\n", falseType.String(), falseType)
	}

	// Distributive conditional types: when checkType is a union, distribute over its members
	// This implements TypeScript's distributive conditional types behavior
	// e.g., ("a" | "b" | "c") extends "b" ? never : T  =>  ("a" extends "b" ? never : "a") | ("b" extends "b" ? never : "b") | ("c" extends "b" ? never : "c")
	// When the falseType equals the original checkType (as in Exclude<T, U> = T extends U ? never : T),
	// each distributed member replaces T in the false branch.
	if unionCheck, ok := checkType.(*types.UnionType); ok && distributive {
		var resultTypes []types.Type
		for _, member := range unionCheck.Types {
			// Substitute: if falseType is the same union as checkType, use the member
			effectiveFalse := falseType
			if falseType != nil && falseType.Equals(checkType) {
				effectiveFalse = member
			}
			effectiveTrue := trueType
			if trueType != nil && trueType != types.Never && trueType.Equals(checkType) {
				effectiveTrue = member
			}
			result := c.computeConditionalType(member, extendsType, effectiveTrue, effectiveFalse)
			if result == nil {
				return nil // a member cannot be decided yet: neither can the union
			}
			if result != types.Never {
				resultTypes = append(resultTypes, result)
			}
		}
		if len(resultTypes) == 0 {
			return types.Never
		}
		return types.NewUnionType(resultTypes...)
	}

	// T[K] with T or K still a type parameter (a mapped type's value before
	// its key is substituted) isn't known yet: defer, rather than let the
	// unresolved indexed access count as assignable and pick the true branch.
	// The same holds on the extends side: zod's optionalKeys is
	// `{ [k in keyof T]: undefined extends T[k] ? k : never }`. A bare type
	// parameter on either side defers too: zod's CatchallOutput<T> is
	// `ZodType extends T ? unknown : ...`, decided only once T is known.
	if c.conditionWaits(checkType, extendsType, 0) {
		return nil
	}
	checkType, extendsType = c.settleSide(checkType), c.settleSide(extendsType)

	// A reference to a generic declared later (ZodTypeAny = ZodType<any, any,
	// any>, resolved before class ZodType) is instantiated now if it can be,
	// and otherwise the conditional waits: deciding against a placeholder
	// picks the wrong branch.
	for _, side := range []*types.Type{&checkType, &extendsType} {
		ref, ok := (*side).(*types.GenericTypeAliasForwardReference)
		if !ok {
			continue
		}
		if c.aliasConditionWaits(ref, 0) {
			return nil
		}
		if inst := c.instantiateAliasReference(ref); inst != nil {
			*side = inst
		} else if c.declaredTypeNames[ref.AliasName] {
			return nil
		}
	}

	// A side that still mentions a class or generic not declared yet (a
	// hoisted alias naming ZodOptional<ZodNumber>) cannot be judged; settleType
	// evaluates it where the alias is used.
	if c.mentionsUndeclared(checkType, 0) || c.mentionsUndeclared(extendsType, 0) {
		return nil
	}

	// Check if we have unresolved TypeofType that we should defer
	if c.containsUnresolvedTypeofType(checkType) || c.containsUnresolvedTypeofType(extendsType) {
		debugPrintf("// [ConditionalType] Contains unresolved TypeofType, deferring evaluation\n")
		c.deferredQueries = true
		// Return the conditional type as-is to be resolved later
		return &types.ConditionalType{
			CheckType:   checkType,
			ExtendsType: extendsType,
			TrueType:    trueType,
			FalseType:   falseType,
		}
	}

	// Resolve typeof forward references before processing
	checkType = c.resolveTypeofTypeIfNeeded(checkType)
	extendsType = c.resolveTypeofTypeIfNeeded(extendsType)
	for _, side := range []*types.Type{&checkType, &extendsType} {
		if _, isConditional := (*side).(*types.ConditionalType); isConditional {
			// ThisParameterType<typeof f>, deferred until f had a type.
			*side = c.resolveTypeofInType(*side)
		}
	}

	if checkerDebug {
		debugPrintf("// [ConditionalType] After resolving typeof: CheckType: %s (Go type: %T)\n", checkType.String(), checkType)
	}
	if checkerDebug {
		debugPrintf("// [ConditionalType] After resolving typeof: ExtendsType: %s (Go type: %T)\n", extendsType.String(), extendsType)
	}

	// A side that still holds type parameters (`[A] extends [B]`, `{ a: A }
	// extends { a: B }`) is decided false only when it fails with every
	// parameter as any, tsc's permissive instantiation; failing as written
	// it waits for its arguments.
	if params := genericParamsOf(checkType, extendsType); len(params) > 0 {
		if !c.inferFromConditional(checkType, extendsType, map[string]types.Type{}) {
			permissive := make(map[string]types.Type, len(params))
			for name := range params {
				permissive[name] = types.Any
			}
			if c.inferFromConditional(c.substituteTypes(checkType, permissive), c.substituteTypes(extendsType, permissive), map[string]types.Type{}) {
				return nil
			}
			if holdsParamsInConditions(checkType) || holdsParamsInConditions(extendsType) {
				return nil
			}
			return falseType
		}
	}

	// Check if the extends type contains infer types that we need to match
	inferences := make(map[string]types.Type)
	if c.inferFromConditional(checkType, extendsType, inferences) {
		if checkerDebug {
			debugPrintf("// [ConditionalType] Inference successful with %d captured types\n", len(inferences))
		}

		// `any extends U ? X : Y` is both branches: NonNullable<any> is any.
		if checkType == types.Any && len(inferences) == 0 {
			return types.NewUnionType(c.inferAsAny(trueType), falseType)
		}

		// Apply the inferences to the true type
		fillInferences(extendsType, inferences)
		substitutedTrueType := c.substituteInferredTypes(trueType, inferences)
		if checkerDebug {
			debugPrintf("// [ConditionalType] YES with inference: %s extends %s -> %s\n",
				checkType.String(), extendsType.String(), substitutedTrueType.String())
		}
		return substitutedTrueType
	}

	// `any` matches any pattern: both branches, with `infer X` taken as any.
	if checkType == types.Any {
		return types.NewUnionType(c.inferAsAny(trueType), falseType)
	}

	// Fallback to basic assignability check without inference
	if c.rel.IsAssignable(checkType, extendsType) {
		if checkerDebug {
			debugPrintf("// [ConditionalType] YES: %s extends %s -> %s\n", checkType.String(), extendsType.String(), trueType.String())
		}
		fillInferences(extendsType, inferences)
		return c.substituteInferredTypes(trueType, inferences)
	} else {
		if checkerDebug {
			debugPrintf("// [ConditionalType] NO: %s does not extend %s -> %s\n", checkType.String(), extendsType.String(), falseType.String())
		}
		return falseType
	}
}

// computeIndexedAccessType computes the result of an indexed access type like T[K]
// withOptionalUndefined is an optional property's type as an indexed access
// reads it: `{ a?: X }["a"]` is X | undefined under strictNullChecks.
func (c *Checker) withOptionalUndefined(obj *types.ObjectType, name string, propType types.Type) types.Type {
	if !c.rel.StrictNullChecks || !obj.IsPropertyOptional(name) {
		return propType
	}
	return types.NewUnionType(propType, types.Undefined)
}

// arrayMemberType is the type of the member name of t, an array or a tuple:
// its length or a method for its elements. It is nil for any other type.
func (c *Checker) arrayMemberType(t types.Type, name string) types.Type {
	element := types.Type(nil)
	switch tt := t.(type) {
	case *types.ArrayType:
		if name == "length" {
			return types.Number
		}
		element = tt.ElementType
	case *types.TupleType:
		if name == "length" {
			if len(tt.Variadic) > 0 {
				return nil // [...A, ...B] before A and B are known
			}
			return tupleLengthType(tt)
		}
		element = getTupleElementUnion(tt)
	default:
		return nil
	}
	if method := c.env.GetPrimitivePrototypeMethodType("array", name); method != nil {
		return types.ElementMethod(method, element)
	}
	return nil
}

// tupleLengthType is the type of t's length: a number literal for each count
// of elements t can have, or number when it has a rest element.
func tupleLengthType(t *types.TupleType) types.Type {
	if t.RestElementType != nil {
		return types.Number
	}
	fewest := len(t.ElementTypes)
	for fewest > 0 && fewest <= len(t.OptionalElements) && t.OptionalElements[fewest-1] {
		fewest--
	}
	var lengths []types.Type
	for n := fewest; n <= len(t.ElementTypes); n++ {
		lengths = append(lengths, &types.LiteralType{Value: vm.Number(float64(n)), Regular: true})
	}
	return types.NewUnionType(lengths...)
}

func (c *Checker) computeIndexedAccessType(objectType, indexType types.Type) types.Type {
	if mapped, ok := objectType.(*types.MappedType); ok && indexType == types.Never {
		if _, overKeys := mapped.ConstraintType.(*types.KeyofType); overKeys {
			// No key, whatever the mapped type's keys turn out to be:
			// `{ [K in keyof unknown]: ... }[never]`. (Record<string, X>
			// has an index signature, which answers for never too.)
			return types.Never
		}
	}
	objectType = types.Unwrap(objectType)
	// `(typeof X)[K]` written before X had a type: index X's type now.
	if _, ok := objectType.(*types.TypeofType); ok {
		objectType = c.resolveTypeofTypeIfNeeded(objectType)
		if _, still := objectType.(*types.TypeofType); still {
			return nil
		}
	}
	// A type that reads a member of itself, `next: List["head"]`: index what
	// its name stands for once it has its members.
	switch ref := objectType.(type) {
	case *types.TypeAliasForwardReference:
		if ref.Resolve != nil {
			r := ref.Resolve()
			if _, still := r.(*types.TypeAliasForwardReference); !still && r != nil {
				objectType = r
			}
		}
	case *types.ParameterizedForwardReferenceType:
		if !c.classIsOpen(ref.ClassName) {
			if r, ok := c.resolveParameterizedForwardReference(ref).(*types.ObjectType); ok {
				objectType = r
			}
		}
	}
	// A reference to a generic declared after it was written (or in a module
	// of an import cycle not done declaring then): index what it names now.
	if ref, ok := objectType.(*types.GenericTypeAliasForwardReference); ok {
		r := c.instantiateAliasReference(ref)
		if r != nil && r != objectType {
			if _, still := r.(*types.GenericTypeAliasForwardReference); !still {
				objectType = r
			}
		}
	}
	// An instance of a built-in generic: `Promise<T>["then"]`.
	if inst, ok := objectType.(*types.InstantiatedType); ok {
		if o, ok := inst.Substitute().(*types.ObjectType); ok {
			objectType = o
		}
	}
	if enum, ok := indexType.(*types.EnumType); ok {
		// An enum is the union of its members.
		parts := make([]types.Type, 0, len(enum.Members))
		for _, name := range enum.OrderedMemberNames() {
			t, found := c.keyedMember(objectType, enum.Members[name], 0)
			if !found {
				return nil
			}
			parts = append(parts, t)
		}
		return types.NewUnionType(parts...)
	}
	if member, ok := indexType.(*types.EnumMemberType); ok {
		if t, found := c.keyedMember(objectType, member, 0); found {
			return t
		}
		return nil
	}
	// any[K] is any once K is known (TRoot['ctx'] with TRoot inferred as
	// any).
	if objectType == types.Any {
		if _, generic := indexType.(*types.TypeParameterType); !generic {
			return types.Any
		}
	}
	// (A & B)[K] is A[K] & B[K] over the members that have K; (A | B)[K] is
	// A[K] | B[K] and needs K in every member.
	switch ot := objectType.(type) {
	case *types.IntersectionType:
		var parts []types.Type
		for _, member := range ot.Types {
			member = c.withThisArgument(member, ot)
			if t := c.computeIndexedAccessType(member, indexType); t != nil {
				parts = append(parts, t)
			}
		}
		if len(parts) == 0 {
			return nil
		}
		return types.NewIntersectionType(parts...)
	case *types.UnionType:
		parts := make([]types.Type, 0, len(ot.Types))
		for _, member := range ot.Types {
			t := c.computeIndexedAccessType(member, indexType)
			if t == nil {
				return nil
			}
			parts = append(parts, t)
		}
		return types.NewUnionType(parts...)
	}
	// `Required<any>[number]`: a mapped type is indexed through its expansion.
	if mapped, ok := objectType.(*types.MappedType); ok {
		if t := c.mappedMemberType(mapped, indexType); t != nil {
			return t
		}
		if expanded := c.expandMappedType(mapped); expanded != nil {
			objectType = expanded
		}
	}
	// T[string | number] is T[string] | T[number] (Record<string, V>
	// indexed by keyof Record<string, V>).
	if iu, ok := indexType.(*types.UnionType); ok && len(iu.Types) > 0 && slices.ContainsFunc(iu.Types, func(t types.Type) bool { return t == types.String || t == types.Number }) {
		parts := make([]types.Type, 0, len(iu.Types))
		for _, k := range iu.Types {
			t := c.computeIndexedAccessType(objectType, k)
			if t == nil {
				parts = nil
				break
			}
			parts = append(parts, t)
		}
		if parts != nil {
			return types.NewUnionType(parts...)
		}
	}
	// No key at all: `{}[keyof {}]` is never, unless an index signature
	// answers for any key.
	if indexType == types.Never {
		switch obj := objectType.(type) {
		case *types.ObjectType:
			for _, sig := range obj.IndexSigs() {
				if sig.KeyType == types.String || sig.KeyType == types.Number {
					return sig.ValueType
				}
			}
			return types.Never
		case *types.Primitive, *types.LiteralType:
			if c.rel.GetWidenedType(obj) == types.String {
				return types.String
			}
			return types.Never
		case *types.ArrayType:
			return obj.ElementType
		case *types.TupleType:
			return getTupleElementUnion(obj)
		}
	}
	// A primitive key reads the matching index signature.
	if obj, ok := objectType.(*types.ObjectType); ok && (indexType == types.String || indexType == types.Number) {
		for _, sig := range obj.IndexSigs() {
			if sig.KeyType == indexType || (indexType == types.Number && sig.KeyType == types.String) {
				return sig.ValueType
			}
		}
	}
	// Arrays and tuples, readonly or not, indexed by a number: `T[][0]`,
	// `(typeof TUPLE)[number]` (#638).
	elementsOf := c.resolveTypeofTypeIfNeeded(objectType)
	if ro, ok := elementsOf.(*types.ReadonlyType); ok {
		elementsOf = ro.InnerType
	}
	if lit, ok := indexType.(*types.LiteralType); ok && lit.Value.Type() == vm.TypeString {
		// An element of a tuple by its name, `T["0"]`.
		if _, isTuple := elementsOf.(*types.TupleType); isTuple {
			if i, err := strconv.Atoi(lit.Value.AsString()); err == nil && i >= 0 && strconv.Itoa(i) == lit.Value.AsString() {
				indexType = &types.LiteralType{Value: vm.Number(float64(i))}
			}
		}
	}
	if isNumericIndexType(indexType) {
		switch ot := elementsOf.(type) {
		case *types.ArrayType:
			return ot.ElementType
		case *types.TupleType:
			if lit, ok := indexType.(*types.LiteralType); ok {
				i := int(lit.Value.ToFloat())
				if float64(i) == lit.Value.ToFloat() && i >= 0 && i < len(ot.ElementTypes) {
					elem := ot.ElementTypes[i]
					if i < len(ot.OptionalElements) && ot.OptionalElements[i] {
						elem = types.NewUnionType(elem, types.Undefined)
					}
					return elem
				}
				if ot.RestElementType != nil && i >= len(ot.ElementTypes) {
					return tupleRestElement(ot)
				}
				return nil
			}
			return getTupleElementUnion(ot)
		}
	}
	// A member of an array by its name: `string[]["map"]`.
	if lit, ok := indexType.(*types.LiteralType); ok && lit.Value.Type() == vm.TypeString {
		if t := c.arrayMemberType(elementsOf, lit.Value.AsString()); t != nil {
			return t
		}
	}

	// Handle object types with specific string literal keys
	if objType, ok := objectType.(*types.ObjectType); ok {
		// Case: Object["propertyName"] where "propertyName" is a string literal
		if literalType, ok := indexType.(*types.LiteralType); ok {
			if literalType.Value.Type() == vm.TypeString || literalType.Value.IsNumber() {
				strVal := literalKeyName(literalType)
				// Look up the property directly, inherited members included
				if propType, exists := objType.EffectiveProperty(strVal); exists {
					return c.withOptionalUndefined(objType, strVal, propType)
				}
				// Otherwise a string index signature has it (tailwind's
				// CustomThemeConfig['anything']), or it is missing (TS2339,
				// reported where the type is written).
				for _, sig := range objType.IndexSigs() {
					if sig.KeyType == types.String || sig.KeyType == types.Number && literalType.Value.IsNumber() {
						return sig.ValueType
					}
				}
				return nil
			}
		}

		if objType.Incomplete() {
			return nil
		}

		// Include members inherited from base types (classes, interfaces)
		props := objType.GetEffectiveProperties()

		// Case: Object[keyof Object] - return union of all property types
		if keyofType, ok := indexType.(*types.KeyofType); ok {
			if keyofType.OperandType.Equals(objectType) {
				// Collect all property types
				var propTypes []types.Type
				for _, propName := range types.SortedPropertyNames(props) {
					propTypes = append(propTypes, c.withOptionalUndefined(objType, propName, props[propName]))
				}
				if len(propTypes) == 0 {
					return types.Never // No properties means never
				}
				if len(propTypes) == 1 {
					return propTypes[0] // Single property type
				}
				return types.NewUnionType(propTypes...) // Union of all property types
			}
		}

		// Case: Object[union of string literals] - return union of corresponding property types
		if unionType, ok := indexType.(*types.UnionType); ok {
			var resultTypes []types.Type
			for _, memberType := range unionType.Types {
				if literalType, ok := memberType.(*types.LiteralType); ok {
					if literalType.Value.Type() == vm.TypeString || literalType.Value.IsNumber() {
						strVal := literalKeyName(literalType)
						if propType, exists := props[strVal]; exists {
							resultTypes = append(resultTypes, c.withOptionalUndefined(objType, strVal, propType))
						}
					}
				}
			}
			if len(resultTypes) == 0 {
				return nil // Couldn't resolve any properties
			}
			if len(resultTypes) == 1 {
				return resultTypes[0]
			}
			return types.NewUnionType(resultTypes...)
		}
	}

	// TODO: Handle other cases like:
	// - Array[number] should return the element type
	// - Tuple[number] should return union of tuple element types
	// - Generic type parameters T[K] with constraints

	// For now, return nil to indicate it couldn't be resolved immediately
	return nil
}

// mappedMemberType is the type of one member of a mapped type over keys
// written out, `{ [K in 200 | 201 | ...]: X<K> }[200]`: X<200>, without
// working out the others (tsc's substituteIndexedMappedType). It is nil when
// the mapped type has to be expanded to tell.
func (c *Checker) mappedMemberType(mapped *types.MappedType, indexType types.Type) types.Type {
	key, ok := indexType.(*types.LiteralType)
	keys, isUnion := mapped.ConstraintType.(*types.UnionType)
	if !ok || !isUnion || mapped.NameType != nil || mapped.ModifiersType != nil ||
		!slices.ContainsFunc(keys.Types, func(k types.Type) bool { return k.Equals(key) }) {
		return nil
	}
	t := c.substituteTypeParameterInType(mapped.ValueType, mapped.TypeParameter, key)
	if t == nil {
		return nil
	}
	switch mapped.OptionalModifier {
	case "+":
		if c.rel.StrictNullChecks {
			t = types.NewUnionType(t, types.Undefined)
		}
	case "-":
		t = removeUndefinedMember(t)
	}
	return t
}

// instantiatedIndexedAccess is computeIndexedAccessType for a T[K] whose
// parts were just substituted. A property that the object turns out not to
// have (`R["Reply"]` with R constrained to `{ Reply?: unknown }` given `{}`)
// is unknown, as in tsc, where only an access written out is an error.
func (c *Checker) instantiatedIndexedAccess(objectType, indexType types.Type) types.Type {
	if t := c.computeIndexedAccessType(objectType, indexType); t != nil {
		return t
	}
	if key, ok := indexType.(*types.LiteralType); ok && key.Value.Type() == vm.TypeString && c.hasAllMembers(objectType) {
		return types.Unknown
	}
	return nil
}

// hasAllMembers reports whether t is an object type, or an intersection or
// union of such, that is not still waiting for members.
func (c *Checker) hasAllMembers(t types.Type) bool {
	switch tt := t.(type) {
	case *types.ObjectType:
		return !tt.Incomplete() && !c.hasOpaqueBase(tt, 0)
	case *types.IntersectionType:
		return !slices.ContainsFunc(tt.Types, func(m types.Type) bool { return !c.hasAllMembers(m) })
	case *types.UnionType:
		return !slices.ContainsFunc(tt.Types, func(m types.Type) bool { return !c.hasAllMembers(m) })
	}
	return false
}

// keysInUnion is constraint, the keys a mapped type iterates over, with the
// members of a union that are the keys of a known object written out: `P |
// keyof Params<Rest>`.
func (c *Checker) keysInUnion(constraint types.Type) types.Type {
	union, ok := constraint.(*types.UnionType)
	if !ok || !slices.ContainsFunc(union.Types, func(m types.Type) bool { _, isKeyof := m.(*types.KeyofType); return isKeyof }) {
		return constraint
	}
	members := slices.Clone(union.Types)
	for i, m := range members {
		keyof, ok := m.(*types.KeyofType)
		if !ok {
			continue
		}
		operand := c.resolveStructural(keyof.OperandType)
		if ref, ok := operand.(*types.GenericTypeAliasForwardReference); ok {
			if operand = c.resolveStructural(c.instantiateAliasReference(ref)); operand == nil {
				continue
			}
		}
		if obj, ok := c.structuralObject(operand); ok && !obj.Incomplete() {
			if keys := c.computeKeyofType(obj); keys != nil {
				members[i] = keys
			}
		}
	}
	return types.NewUnionType(members...)
}

// expandMappedType expands a mapped type to a concrete ObjectType
// Example: { [P in keyof Person]?: Person[P] } → { name?: string; age?: number }
func (c *Checker) expandMappedType(mappedType *types.MappedType) types.Type {
	if mappedType == nil {
		return nil
	}

	if mappedType.NameType != nil {
		return c.expandRemappedType(mappedType)
	}

	// Get the constraint type (what we're iterating over)
	constraintType := mappedType.ConstraintType
	if constraintType == nil {
		return nil
	}
	// An alias imported from a module in an import cycle before it was
	// declared ([P in ProcedureType]), and `(typeof xs)[number]` written
	// before xs had a type.
	if _, ok := constraintType.(*types.GenericTypeAliasForwardReference); ok {
		constraintType = c.resolveTypeAlias(constraintType)
	}
	constraintType = c.keysInUnion(c.resolveTypeofTypeIfNeeded(constraintType))

	// Handle keyof constraint: [P in keyof SomeType]
	var iterationKeys []types.Type
	var primitiveKeys []types.Type
	var sourceObjectType *types.ObjectType // Track source object for inheriting optionality
	if keyofType, ok := constraintType.(*types.KeyofType); ok {
		// Get the keys from the keyof operand
		operandType := c.resolveStructural(keyofType.OperandType)
		if ref, ok := operandType.(*types.GenericTypeAliasForwardReference); ok {
			if inst := c.instantiateAliasReference(ref); inst != nil {
				operandType = c.resolveStructural(inst)
			}
		}
		if o, ok := operandType.(*types.ObjectType); ok && o.Incomplete() {
			return nil
		}
		if objType, ok := c.structuralObject(operandType); ok {
			sourceObjectType = objType
			// Extract all property names as literal types
			for _, propName := range objType.PropertyNames() {
				iterationKeys = append(iterationKeys, objType.KeyType(propName))
			}
		} else if operandType == types.Any {
			// For keyof any, we can't enumerate specific keys, so this mapped type
			// should act like any for property access - return Any
			return types.Any
		}
	} else if unionType, ok := constraintType.(*types.UnionType); ok {
		if types.MentionsInfer(unionType) {
			return nil // what an enclosing conditional type infers is awaited
		}
		// Handle direct union constraint: [P in "name" | "age"]; string,
		// number and symbol members (`keyof any`) give index signatures.
		iterationKeys = unionType.Types
		for _, m := range unionType.Types {
			if m == types.String || m == types.Number || m == types.Symbol {
				primitiveKeys = append(primitiveKeys, m)
			}
		}
	} else if literalType, ok := constraintType.(*types.LiteralType); ok {
		// Handle single literal constraint: [P in "name"]
		iterationKeys = []types.Type{literalType}
	} else if constraintType == types.String {
		// Handle case where constraint is 'string' (e.g., Record<string, V>)
		// Create an ObjectType with a string index signature
		resultObj := types.NewObjectType()
		valueType := mappedType.ValueType
		// Substitute the type parameter with string in the value type
		if valueType != nil {
			valueType = c.substituteTypeParameterInType(valueType, mappedType.TypeParameter, types.String)
			if valueType == nil {
				valueType = types.Any
			}
			// Resolve IndexedAccessType: any[X] -> any
			if iat, ok := valueType.(*types.IndexedAccessType); ok {
				if iat.ObjectType == types.Any {
					valueType = types.Any
				}
			}
		} else {
			valueType = types.Any
		}
		resultObj.Materialize()
		resultObj.IndexSignatures = append(resultObj.IndexSigs(), &types.IndexSignature{
			KeyType:   types.String,
			ValueType: valueType,
		})
		return resultObj
	} else if constraintType == types.Number {
		// Handle case where constraint is 'number'
		resultObj := types.NewObjectType()
		valueType := mappedType.ValueType
		if valueType != nil {
			valueType = c.substituteTypeParameterInType(valueType, mappedType.TypeParameter, types.Number)
			if valueType == nil {
				valueType = types.Any
			}
		} else {
			valueType = types.Any
		}
		resultObj.Materialize()
		resultObj.IndexSignatures = append(resultObj.IndexSigs(), &types.IndexSignature{
			KeyType:   types.Number,
			ValueType: valueType,
		})
		return resultObj
	} else if condType, ok := constraintType.(*types.ConditionalType); ok {
		// Handle conditional type constraints like Exclude<keyof T, K>
		// Distribute the conditional type over its check type to compute the result
		var checkKeys []types.Type
		switch ct := condType.CheckType.(type) {
		case *types.KeyofType:
			if objType, ok := ct.OperandType.(*types.ObjectType); ok {
				sourceObjectType = objType
				for propName := range objType.Props() {
					checkKeys = append(checkKeys, objType.KeyType(propName))
				}
			}
		case *types.UnionType:
			checkKeys = ct.Types
		case *types.LiteralType:
			checkKeys = []types.Type{ct}
		}
		// Distribute: for each key, evaluate the conditional type
		for _, key := range checkKeys {
			extends := key.Equals(condType.ExtendsType)
			if !extends {
				// Check if key is a member of a union ExtendsType
				if unionExtends, ok := condType.ExtendsType.(*types.UnionType); ok {
					for _, member := range unionExtends.Types {
						if key.Equals(member) {
							extends = true
							break
						}
					}
				}
			}
			if extends {
				// Key extends the excluded type - use TrueType
				if condType.TrueType != types.Never {
					iterationKeys = append(iterationKeys, condType.TrueType)
				}
				// If TrueType is Never, this key is excluded (filtered out)
			} else {
				// Key does not extend the excluded type - use FalseType
				// For Exclude, FalseType is typically the key itself
				iterationKeys = append(iterationKeys, key)
			}
		}
	} else if constraintType == types.Never {
		// No keys: `{ [K in never]: X }` is `{}` (zod's addQuestionMarks
		// when every key is optional).
		return types.NewObjectType()
	} else {
		// Unsupported constraint type for now
		return nil
	}

	if len(iterationKeys) == 0 {
		if _, ok := constraintType.(*types.KeyofType); ok && sourceObjectType != nil {
			// keyof an object without members, but perhaps with index
			// signatures (`{ [K in keyof Record<string, V>]: ... }`).
			result := types.NewObjectType()
			if sigs := c.mappedIndexSignatures(mappedType, sourceObjectType); len(sigs) > 0 {
				result.Materialize()
				result.IndexSignatures = sigs
			}
			return result
		}
		return nil
	}

	if sourceObjectType == nil && mappedType.ModifiersType != nil {
		modifiers := c.resolveStructural(mappedType.ModifiersType)
		if objType, ok := c.structuralObject(modifiers); ok {
			sourceObjectType = objType
		} else if u, ok := modifiers.(*types.UnionType); ok {
			sourceObjectType = c.unionModifiersObject(u)
		}
	}

	// Create the expanded object type
	properties := make(map[string]types.Type)
	var propertyOrder []string
	optionalProperties := make(map[string]bool)

	readOnlyProperties := make(map[string]bool)
	stringKeys := &types.ObjectType{}
	// See substituteMappedKey.
	keyless := map[*types.ObjectType]*types.ObjectType{}
	// For each key in the iteration, compute the resulting property
	for _, keyType := range iterationKeys {
		literalType, ok := keyType.(*types.LiteralType)
		if !ok {
			continue
		}
		var keyName string
		switch {
		case literalType.Value.Type() == vm.TypeString:
			keyName = literalType.Value.AsString()
			stringKeys.NoteStringKey(keyName)
		case literalType.Value.IsNumber():
			// `{ [V in 400 | -32700]: ... }` names members "400" and "-32700".
			keyName = jsNumberKey(literalType.Value.ToFloat())
		default:
			continue // Skip symbol and other keys for now
		}

		// Compute the value type for this property
		// We need to substitute P with the current key in the value type
		valueType := c.substituteMappedKey(mappedType.ValueType, mappedType.TypeParameter, keyType, keyless)

		if valueType != nil {
			types.SetOrdered(properties, &propertyOrder, keyName, valueType)

			// Handle optional modifier
			if mappedType.OptionalModifier == "+" {
				// Explicitly make property optional
				optionalProperties[keyName] = true
			} else if mappedType.OptionalModifier == "-" {
				// Explicitly make property required (remove optional), and
				// with it the `undefined` the optionality contributed.
				optionalProperties[keyName] = false
				types.SetOrdered(properties, &propertyOrder, keyName, removeUndefinedMember(valueType))
			} else if mappedType.OptionalModifier == "" && sourceObjectType != nil {
				// No modifier: inherit optionality from source type
				if sourceObjectType.IsPropertyOptional(keyName) {
					optionalProperties[keyName] = true
				}
			}

			// Readonly modifier, likewise inherited by a homomorphic mapping.
			switch mappedType.ReadonlyModifier {
			case "+":
				readOnlyProperties[keyName] = true
			case "":
				if sourceObjectType != nil && sourceObjectType.ReadOnlyProps()[keyName] {
					readOnlyProperties[keyName] = true
				}
			}
		}
	}

	// Create the expanded object type
	return &types.ObjectType{
		Properties:         properties,
		PropertyOrder:      propertyOrder,
		OptionalProperties: optionalProperties,
		StringKeys:         stringKeys.StringKeys,
		ReadOnlyProperties: readOnlyProperties,
		CallSignatures:     []*types.Signature{}, // Mapped types don't create call signatures
		IndexSignatures:    append(c.mappedIndexSignatures(mappedType, sourceObjectType), c.primitiveKeyIndexSignatures(mappedType, primitiveKeys)...),
	}
}

// primitiveKeyIndexSignatures are the index signatures a mapped type over
// string, number or symbol keys produces: `{ [P in keyof any]: T }` is
// `{ [x: string]: T; [x: number]: T; [x: symbol]: T }`, as in tsc.
func (c *Checker) primitiveKeyIndexSignatures(mappedType *types.MappedType, keys []types.Type) []*types.IndexSignature {
	var sigs []*types.IndexSignature
	for _, k := range keys {
		var valueType types.Type = types.Any
		if mappedType.ValueType != nil {
			if v := c.substituteTypeParameterInType(mappedType.ValueType, mappedType.TypeParameter, k); v != nil {
				valueType = v
				if iat, ok := v.(*types.IndexedAccessType); ok && iat.ObjectType == types.Any {
					valueType = types.Any
				}
			}
		}
		sigs = append(sigs, &types.IndexSignature{KeyType: k, ValueType: valueType})
	}
	return sigs
}

// unionModifiersObject is the modifiers of a union's properties, for a
// mapped type that copies them (Pick<A | B, K>, Omit over a union): a
// property is optional, or readonly, when it is so in some member, as tsc's
// union properties are. nil when a member is not an object type.
func (c *Checker) unionModifiersObject(u *types.UnionType) *types.ObjectType {
	result := types.NewObjectType()
	optional := map[string]bool{}
	readonly := map[string]bool{}
	for _, m := range u.Types {
		obj, ok := c.structuralObject(c.resolveStructural(m))
		if !ok {
			return nil
		}
		for _, name := range obj.PropertyNames() {
			if _, seen := result.Props()[name]; !seen {
				result.SetProperty(name, types.Any)
			}
			if obj.IsPropertyOptional(name) {
				optional[name] = true
			}
			if obj.ReadOnlyProps()[name] {
				readonly[name] = true
			}
		}
	}
	result.Materialize()
	result.OptionalProperties = optional
	result.ReadOnlyProperties = readonly
	return result
}

// mappedIndexSignatures maps the index signatures of a homomorphic mapped
// type's source (`{ [P in keyof Foo]: X }` with Foo's `[x: string]: V`):
// each becomes one whose value is X for that key type, with the mapped
// type's ? and readonly modifiers applied.
func (c *Checker) mappedIndexSignatures(mt *types.MappedType, source *types.ObjectType) []*types.IndexSignature {
	if source == nil {
		return []*types.IndexSignature{}
	}
	var sigs []*types.IndexSignature
	for _, sig := range source.IndexSigs() {
		if sig == nil || sig.IsMapped || sig.Synthetic || (sig.KeyType != types.String && sig.KeyType != types.Number) {
			continue
		}
		value := c.substituteTypeParameterInType(mt.ValueType, mt.TypeParameter, sig.KeyType)
		if ia, ok := value.(*types.IndexedAccessType); ok {
			if obj, isObj := ia.ObjectType.(*types.ObjectType); isObj && obj == source && ia.IndexType == sig.KeyType {
				value = sig.ValueType
			}
		}
		if value == nil {
			value = types.Any
		}
		if mt.OptionalModifier == "+" {
			value = types.NewUnionType(value, types.Undefined)
		}
		readonly := sig.Readonly
		switch mt.ReadonlyModifier {
		case "+":
			readonly = true
		case "-":
			readonly = false
		}
		sigs = append(sigs, &types.IndexSignature{KeyType: sig.KeyType, ValueType: value, Readonly: readonly, ParamName: sig.ParamName})
	}
	if sigs == nil {
		return []*types.IndexSignature{}
	}
	return sigs
}

// substituteMappedKey is t, a part of a mapped type, for one key. keyless
// holds the object types known not to mention the key parameter, which are
// the same for every key: finding that out walks all they lead to.
func (c *Checker) substituteMappedKey(t types.Type, paramName string, key types.Type, keyless map[*types.ObjectType]*types.ObjectType) types.Type {
	memo := maps.Clone(keyless)
	result := c.substituteTypeParameterInTypeMemo(t, paramName, key, memo)
	for obj, substituted := range memo {
		if obj == substituted {
			keyless[obj] = obj
		}
	}
	return result
}

// substituteTypeParameterInType substitutes a type parameter with a concrete type
// This is used when expanding mapped types to replace P with specific literal types
func (c *Checker) substituteTypeParameterInType(targetType types.Type, paramName string, replacement types.Type) types.Type {
	return c.substituteTypeParameterInTypeMemo(targetType, paramName, replacement, map[*types.ObjectType]*types.ObjectType{})
}

// substituteTypeParameterInTypeMemo is substituteTypeParameterInType with the
// object types already being rewritten: a self-referencing object (a class
// whose method returns Wrap<this>) maps to its in-progress copy instead of
// recursing forever.
func (c *Checker) substituteTypeParameterInTypeMemo(targetType types.Type, paramName string, replacement types.Type, memo map[*types.ObjectType]*types.ObjectType) types.Type {
	if targetType == nil {
		return nil
	}
	recur := func(t types.Type) types.Type {
		return c.substituteTypeParameterInTypeMemo(t, paramName, replacement, memo)
	}

	switch typ := targetType.(type) {
	case *types.StringMappingType:
		return types.NewStringMappingType(typ.Kind, recur(typ.Type))
	case *types.TypeParameterType:
		// If this is the type parameter we're looking for, replace it
		if typ.Parameter != nil && typ.Parameter.Name == paramName {
			return replacement
		}
		return targetType

	case *types.ArrayType:
		return &types.ArrayType{
			ElementType: recur(typ.ElementType),
		}

	case *types.TupleType:
		if typ.Variadic != nil {
			return typ.MapVariadic(recur, c.resolveSpread)
		}
		elementTypes := make([]types.Type, len(typ.ElementTypes))
		for i, elementType := range typ.ElementTypes {
			elementTypes[i] = recur(elementType)
		}
		return &types.TupleType{
			ElementTypes:     elementTypes,
			OptionalElements: append([]bool(nil), typ.OptionalElements...),
			RestElementType:  recur(typ.RestElementType),
			Trailing:         types.MapTypes(typ.Trailing, recur),
		}

	case *types.ObjectType:
		if done, ok := memo[typ]; ok {
			return done
		}
		if typ.FilledInPlace() {
			return typ // filled in later, in place (see substituteTypes)
		}
		if mentions, _ := c.objectMayMention(typ, map[string]types.Type{paramName: replacement}); !mentions {
			// A mapped type's key substituted into `Shape[k]` must not copy
			// the class types inside Shape.
			memo[typ] = typ
			return typ
		}
		if substitution := map[string]types.Type{paramName: replacement}; c.closedInstantiation(typ, substitution) {
			// ZodOptional<S[k]> for one k is another ZodOptional, not a copy
			// of its members.
			result, ok := c.substituteTypes(typ, substitution).(*types.ObjectType)
			if ok {
				memo[typ] = result
				return result
			}
		}
		return cloneObjectTypeWithTypesNotify(typ, recur, func(clone *types.ObjectType) { memo[typ] = clone })

	case *types.IndexedAccessType:
		// Handle T[P] where P is the type parameter being substituted
		objectType := recur(typ.ObjectType)
		indexType := recur(typ.IndexType)

		// Try to resolve the indexed access with the substituted types
		resolvedType := c.instantiatedIndexedAccess(objectType, indexType)
		if resolvedType != nil {
			return resolvedType
		}

		// If we can't resolve it, return a new IndexedAccessType with substituted parts
		return &types.IndexedAccessType{
			ObjectType: objectType,
			IndexType:  indexType,
		}

	case *types.UnionType:
		// Recursively substitute in union members
		var substitutedTypes []types.Type
		for _, memberType := range typ.Types {
			substituted := recur(memberType)
			if substituted != nil {
				substitutedTypes = append(substitutedTypes, substituted)
			}
		}
		if len(substitutedTypes) == 0 {
			return nil
		}
		if len(substitutedTypes) == 1 {
			return substitutedTypes[0]
		}
		return types.NewUnionType(substitutedTypes...)

	case *types.MappedType:
		if typ.TypeParameter == paramName {
			// Shadowed by the mapped type's own key parameter.
			return targetType
		}
		return c.substituteTypes(targetType, map[string]types.Type{paramName: replacement})

	case *types.ConditionalType, *types.GenericTypeAliasForwardReference, *types.ReadonlyType, *types.IntersectionType, *types.KeyofType,
		*types.TemplateLiteralType, *types.InstantiatedType, *types.ParameterizedForwardReferenceType, *types.TypePredicateType:
		// Composite types the cases above don't walk: the general name-based
		// substitution does, evaluating a conditional once its parts are
		// concrete (`T[K] extends object ? DeepReadonly<T[K]> : T[K]`, #613).
		return c.substituteTypes(targetType, map[string]types.Type{paramName: replacement})

	default:
		// For other types (primitives, objects, etc.), no substitution needed
		return targetType
	}
}

func cloneObjectTypeWithTypes(obj *types.ObjectType, rewrite func(types.Type) types.Type) *types.ObjectType {
	return cloneObjectTypeWithTypesNotify(obj, rewrite, nil)
}

// cloneObjectTypeWithTypesNotify is cloneObjectTypeWithTypes that hands the
// clone to created before rewriting any member, so a rewrite that meets obj
// again can use the clone.
func cloneObjectTypeWithTypesNotify(obj *types.ObjectType, rewrite func(types.Type) types.Type, created func(*types.ObjectType)) *types.ObjectType {
	if obj == nil {
		return nil
	}

	result := &types.ObjectType{
		Properties:         make(map[string]types.Type, len(obj.Props())),
		PropertyDocs:       obj.PropertyDocs,
		Doc:                obj.Doc,
		OptionalProperties: make(map[string]bool, len(obj.OptionalProps())),
		ReadOnlyProperties: make(map[string]bool, len(obj.ReadOnlyProps())),
		StringKeys:         obj.StringKeyNames(),
		BaseTypes:          append([]types.Type(nil), obj.Bases()...),
		IsReflectIntrinsic: obj.IsReflectIntrinsic,
	}
	if created != nil {
		created(result)
	}
	result.Materialize()
	result.CallSignatures = cloneSignaturesWithTypes(obj.CallSigs(), rewrite)
	result.Materialize()
	result.ConstructSignatures = cloneSignaturesWithTypes(obj.ConstructSigs(), rewrite)

	for _, name := range obj.PropertyNames() {
		propType := obj.Props()[name]
		result.SetProperty(name, rewrite(propType))
	}
	for name, optional := range obj.OptionalProps() {
		result.OptionalProps()[name] = optional
	}
	for name, readonly := range obj.ReadOnlyProps() {
		result.ReadOnlyProps()[name] = readonly
	}
	obj.CopyWriteTypes(result, rewrite)
	if obj.IndexSigs() != nil {
		result.Materialize()
		result.IndexSignatures = make([]*types.IndexSignature, len(obj.IndexSigs()))
		for i, sig := range obj.IndexSigs() {
			if sig == nil {
				continue
			}
			result.IndexSigs()[i] = &types.IndexSignature{
				ParamName:      sig.ParamName,
				KeyType:        rewrite(sig.KeyType),
				ValueType:      rewrite(sig.ValueType),
				IsMapped:       sig.IsMapped,
				TypeParameter:  sig.TypeParameter,
				ConstraintType: rewrite(sig.ConstraintType),
				Synthetic:      sig.Synthetic,
				SymbolName:     sig.SymbolName,
			}
		}
	}
	if obj.ClassMeta != nil {
		// A full copy: SourceClassName and the inheritance fields drive
		// protected/private access checks on an instantiated generic class (#613).
		meta := *obj.ClassMeta
		result.ClassMeta = &meta
	}

	return result
}

func cloneSignaturesWithTypes(signatures []*types.Signature, rewrite func(types.Type) types.Type) []*types.Signature {
	if signatures == nil {
		return nil
	}
	result := make([]*types.Signature, len(signatures))
	for i, sig := range signatures {
		if sig == nil {
			continue
		}
		paramTypes := make([]types.Type, len(sig.ParameterTypes))
		for j, paramType := range sig.ParameterTypes {
			paramTypes[j] = rewrite(paramType)
		}
		result[i] = &types.Signature{
			TypeParameters:    sig.TypeParameters,
			OuterSubstitution: sig.OuterSubstitution,
			ParameterNames:    append([]string(nil), sig.ParameterNames...),
			ParameterTypes:    paramTypes,
			ReturnType:        rewrite(sig.ReturnType),
			OptionalParams:    append([]bool(nil), sig.OptionalParams...),
			IsVariadic:        sig.IsVariadic,
			StrictVariance:    sig.StrictVariance,
			ParamOfTypeParam:  sig.NoteReplacedParams(paramTypes),
			IsMethodDecl:      sig.IsMethodDecl,
			RestParameterType: rewrite(sig.RestParameterType),
			ThisType:          rewrite(sig.ThisType),
			MentionsThis:      sig.MentionsThis,
		}
	}
	return result
}

// isAssignableWithExpansion checks if source can be assigned to target,
// but first expands any mapped types to concrete object types
func (c *Checker) isAssignableWithExpansion(source, target types.Type) bool {
	debugPrintf("// [Checker] isAssignableWithExpansion: source=%T target=%T\n", source, target)
	if checkerDebug {
		debugPrintf("// [Checker] source: %s\n", source.String())
	}
	if checkerDebug {
		debugPrintf("// [Checker] target: %s\n", target.String())
	}

	// Resolve typeof forward references before assignability checking
	source = c.resolveTypeofTypeIfNeeded(source)
	target = c.resolveTypeofTypeIfNeeded(target)

	// Expand target if it's a mapped type or instantiated type containing a mapped type
	expandedTarget := c.expandIfMappedType(target)

	// Expand source if it's a mapped type (less common but possible)
	expandedSource := c.expandIfMappedType(source)

	// Use the standard assignability check with expanded types
	result := c.rel.IsAssignable(expandedSource, expandedTarget)
	debugPrintf("// [Checker] isAssignableWithExpansion result: %v\n", result)
	return result
}

// isArgumentAssignableWithExpansion is like isAssignableWithExpansion, but
// used specifically for checking a value passed as a call argument against
// its parameter type. It additionally tolerates a `void`-returning function
// argument wherever the parameter's declared type is itself a function type
// (see types.Relation.IsAssignableForCallArgument for why this is scoped to call
// arguments rather than general assignability).
func (c *Checker) isArgumentAssignableWithExpansion(source, target types.Type) bool {
	source = c.resolveTypeofTypeIfNeeded(source)
	target = c.resolveTypeofTypeIfNeeded(target)

	expandedTarget := c.expandIfMappedType(target)
	expandedSource := c.expandIfMappedType(source)

	return c.rel.IsAssignableForCallArgument(expandedSource, expandedTarget)
}

// expandIfMappedType expands a type if it's a mapped type or contains a mapped type
func (c *Checker) expandIfMappedType(typ types.Type) types.Type {
	if typ == nil {
		return typ
	}
	typ = c.settleType(typ)

	if checkerDebug {
		debugPrintf("// [Checker] expandIfMappedType called with type: %T %s\n", typ, typ.String())
	}

	// Direct mapped type
	if mappedType, ok := typ.(*types.MappedType); ok {
		if checkerDebug {
			debugPrintf("// [Checker] Found direct mapped type: %s\n", mappedType.String())
		}
		if checkerDebug {
			debugPrintf("// [Checker] Constraint: %T %s\n", mappedType.ConstraintType, mappedType.ConstraintType.String())
		}
		if checkerDebug {
			debugPrintf("// [Checker] ValueType: %T %s\n", mappedType.ValueType, mappedType.ValueType.String())
		}
		expanded := c.expandMappedType(mappedType)
		if expanded != nil {
			if checkerDebug {
				debugPrintf("// [Checker] Direct mapped type expanded to: %s\n", expanded.String())
			}
			return c.settleType(expanded)
		}
		debugPrintf("// [Checker] Direct mapped type expansion failed\n")
		return typ
	}

	// Union members (`Partial<T> | undefined` for an optional parameter)
	if union, ok := typ.(*types.UnionType); ok {
		changed := false
		members := make([]types.Type, len(union.Types))
		for i, member := range union.Types {
			members[i] = c.expandIfMappedType(member)
			if members[i] != member {
				changed = true
			}
		}
		if changed {
			return types.NewUnionType(members...)
		}
		return typ
	}

	// Intersection members (zod's addQuestionMarks<T> is three mapped types
	// intersected)
	if inter, ok := typ.(*types.IntersectionType); ok {
		changed := false
		members := make([]types.Type, len(inter.Types))
		for i, member := range inter.Types {
			members[i] = c.expandIfMappedType(member)
			if members[i] != member {
				changed = true
			}
		}
		if changed {
			return types.NewIntersectionType(members...)
		}
		return typ
	}

	// Instantiated type that might contain a mapped type
	if instantiated, ok := typ.(*types.InstantiatedType); ok {
		debugPrintf("// [Checker] Found InstantiatedType, checking body...\n")
		// Check if the instantiated type's body is a mapped type
		if instantiated.Generic != nil && instantiated.Generic.Body != nil {
			if checkerDebug {
				debugPrintf("// [Checker] InstantiatedType body: %T %s\n", instantiated.Generic.Body, instantiated.Generic.Body.String())
			}
			if mappedType, ok := instantiated.Generic.Body.(*types.MappedType); ok {
				debugPrintf("// [Checker] InstantiatedType contains mapped type, substituting...\n")
				// We need to substitute the type arguments in the mapped type
				substitutedMappedType := c.substituteMappedType(mappedType, instantiated.Generic.TypeParameters, instantiated.TypeArguments)
				if substitutedMappedType != nil {
					if checkerDebug {
						debugPrintf("// [Checker] Substituted mapped type: %s\n", substitutedMappedType.String())
					}
					expanded := c.expandMappedType(substitutedMappedType)
					if expanded != nil {
						if checkerDebug {
							debugPrintf("// [Checker] InstantiatedType expanded to: %s\n", expanded.String())
						}
						return expanded
					}
				}
			}
		}
	}

	debugPrintf("// [Checker] No expansion performed, returning original type\n")
	return typ
}

// maxInferDepth bounds the structural walk of tryInferTypes for types that
// keep expanding into fresh instantiations instead of revisiting a pair.
const maxInferDepth = 100

// inferPair is a (source, target) pair being matched by tryInferTypes.
type inferPair struct{ check, extends types.Type }

// inferFromConditional runs one top-level infer match (one conditional type)
// with its own visited set, so a nested conditional resolved mid-walk can't
// mistake the outer walk's pairs for its own cycles.
func (c *Checker) inferFromConditional(checkType, extendsType types.Type, inferences map[string]types.Type) bool {
	savedVisiting, savedDepth := c.inferVisiting, c.inferDepth
	c.inferVisiting, c.inferDepth = nil, 0
	defer func() { c.inferVisiting, c.inferDepth = savedVisiting, savedDepth }()
	return c.tryInferTypes(checkType, extendsType, inferences)
}

// tryInferTypes attempts to match checkType against extendsType and capture infer types
func (c *Checker) tryInferTypes(checkType, extendsType types.Type, inferences map[string]types.Type) bool {
	// Recursive types (Observable.pipe(): Observable<...>) bring the walk back
	// to a pair it is still matching. Like TypeScript's inference `visited`
	// map, a pair already in progress contributes nothing further and is
	// assumed to match; the depth cap catches ever-growing instantiations.
	if checkType == nil || extendsType == nil {
		return false
	}
	// A generic named before its declaration (a union member of an alias
	// declared further up) is matched as what it stands for.
	if ref, ok := extendsType.(*types.GenericTypeAliasForwardReference); ok {
		if inst := c.instantiateAliasReference(ref); inst != nil {
			extendsType = inst
		}
	}
	if ref, ok := checkType.(*types.GenericTypeAliasForwardReference); ok {
		if inst := c.instantiateAliasReference(ref); inst != nil {
			checkType = inst
		}
	}
	pair := inferPair{checkType, extendsType}
	if c.inferVisiting[pair] || c.inferDepth >= maxInferDepth {
		return true
	}
	if c.inferVisiting == nil {
		c.inferVisiting = make(map[inferPair]bool)
	}
	c.inferVisiting[pair] = true
	c.inferDepth++
	defer func() {
		delete(c.inferVisiting, pair)
		c.inferDepth--
	}()

	if checkerDebug {
		debugPrintf("// [TryInfer] Trying to infer from %s to %s\n", checkType.String(), extendsType.String())
	}
	// any (an any-typed parameter of the checked function) matches any
	// pattern part, and infers any for the `infer` placeholders in it.
	if checkType == types.Any {
		if _, isInfer := extendsType.(*types.InferType); !isInfer {
			var names []string
			collectInferTypeNames(extendsType, &names, map[types.Type]bool{})
			for _, name := range names {
				if existing, found := inferences[name]; found {
					inferences[name] = types.NewUnionType(existing, types.Any)
				} else {
					inferences[name] = types.Any
				}
			}
			return true
		}
	}
	switch et := extendsType.(type) {
	case *types.InferType:
		// `infer X extends C` matches only what C admits.
		if et.Extends != nil && !c.rel.IsAssignable(checkType, et.Extends) {
			return false
		}
		// This is an infer type - capture the checkType
		// If we already have an inference for this parameter, create a union
		if existingType, found := inferences[et.TypeParameter]; found {
			// Create union of existing and new inferred types
			inferences[et.TypeParameter] = types.NewUnionType(existingType, checkType)
		} else {
			inferences[et.TypeParameter] = checkType
		}
		return true

	case *types.InstantiatedType:
		// Promise<X> against Promise<infer T> infers argument by argument;
		// anything else matches the instantiation's members.
		if ct, ok := checkType.(*types.InstantiatedType); ok && ct.Generic == et.Generic && c.tryInferArguments(ct.TypeArguments, et.TypeArguments, inferences) {
			return true
		}
		if expanded := et.Substitute(); expanded != nil && expanded != extendsType {
			if ct, ok := checkType.(*types.InstantiatedType); ok {
				if ce := ct.Substitute(); ce != nil {
					checkType = ce
				}
			}
			return c.tryInferTypes(checkType, expanded, inferences)
		}
		return c.rel.IsAssignable(checkType, extendsType)

	case *types.UnionType:
		if matched, handled := c.tryInferUnionPattern(checkType, et, inferences); handled {
			return matched
		}
		return c.rel.IsAssignable(checkType, extendsType)

	case *types.GenericType:
		// A generic method in the pattern (Obs<infer V>'s map<U>) matches a
		// generic method of the same arity through its body.
		if ct, ok := checkType.(*types.GenericType); ok && len(ct.TypeParameters) == len(et.TypeParameters) {
			return c.tryInferTypes(ct.Body, et.Body, inferences)
		}
		return c.rel.IsAssignable(checkType, extendsType)

	case *types.ObjectType:
		// A generic class's constructor (`typeof Resp` of `class Resp<Q>`)
		// infers through its construct signatures, generic over the class's
		// parameters.
		if g, ok := checkType.(*types.GenericType); ok && len(et.ConstructSigs()) > 0 {
			if sigs := c.extractConstructSignaturesFromType(g); len(sigs) > 0 {
				return c.tryInferFromFunctionTypes(sigs[0], et.ConstructSigs()[0], inferences)
			}
		}
		// Handle function type inference like (...args: any[]) => infer R
		debugPrintf("// [TryInfer] Both are ObjectType\n")
		if ct, ok := checkType.(*types.ObjectType); ok {
			if checkerDebug {
				debugPrintf("// [TryInfer] Check has %d call sigs, %d construct sigs\n", len(ct.CallSigs()), len(ct.ConstructSigs()))
			}
			if checkerDebug {
				debugPrintf("// [TryInfer] Extends has %d call sigs, %d construct sigs\n", len(et.CallSigs()), len(et.ConstructSigs()))
			}
			if len(et.Props()) == 0 && len(et.CallSigs()) == 0 && len(et.ConstructSigs()) == 0 && sameGeneric(ct, et) &&
				c.tryInferArguments(ct.GenericArgs, et.GenericArgs, inferences) {
				return true // its members tell nothing
			}
			// Try call signatures first
			if len(ct.CallSigs()) > 0 && len(et.CallSigs()) > 0 {
				// Match function signature structure (use first call signature)
				debugPrintf("// [TryInfer] Trying call signature inference\n")
				return c.tryInferFromFunctionTypes(ct.CallSigs()[0], et.CallSigs()[0], inferences)
			}
			// Try constructor signatures for ConstructorParameters<T> and InstanceType<T>
			if len(ct.ConstructSigs()) > 0 && len(et.ConstructSigs()) > 0 {
				// Match constructor signature structure (use first construct signature)
				debugPrintf("// [TryInfer] Trying constructor signature inference\n")
				return c.tryInferFromFunctionTypes(ct.ConstructSigs()[0], et.ConstructSigs()[0], inferences)
			}
			// Plain object types: infer property by property, e.g.
			// { a: infer U, b: infer U } against { a: string, b: number }.
			if len(et.Props()) > 0 && len(ct.CallSigs()) == 0 && len(ct.ConstructSigs()) == 0 {
				names := make([]string, 0, len(et.Props()))
				for name := range et.Props() {
					names = append(names, name)
				}
				sort.Strings(names)
				members := ct.Props()
				for _, name := range names {
					checkProp, ok := members[name]
					if !ok {
						members = ct.GetEffectiveProperties() // of its bases too
						checkProp, ok = members[name]
					}
					if !ok && et.IsPropertyOptional(name) {
						continue
					}
					if !ok {
						return false
					}
					if !c.tryInferTypes(checkProp, et.Props()[name], inferences) {
						return false
					}
				}
				if sameGeneric(ct, et) {
					// What no member mentions, the type arguments tell.
					fromArguments := map[string]types.Type{}
					if c.tryInferArguments(ct.GenericArgs, et.GenericArgs, fromArguments) {
						for name, t := range fromArguments {
							if _, known := inferences[name]; !known {
								inferences[name] = t
							}
						}
					}
				}
				return true
			}
		}
		debugPrintf("// [TryInfer] ObjectType inference failed\n")
		return false

	case *types.ArrayType:
		// Handle array type inference like (infer U)[]
		if ct, ok := checkType.(*types.ArrayType); ok {
			return c.tryInferTypes(ct.ElementType, et.ElementType, inferences)
		}
		// Handle tuple to array inference like [string] to any[]
		if ct, ok := checkType.(*types.TupleType); ok {
			debugPrintf("// [TryInfer] Tuple to array: checking if all tuple elements match array element type\n")
			// All tuple elements must be assignable to the array element type
			for i, tupleElementType := range ct.ElementTypes {
				if checkerDebug {
					debugPrintf("// [TryInfer] Checking tuple element %d: %s -> %s\n", i, tupleElementType.String(), et.ElementType.String())
				}
				if !c.tryInferTypes(tupleElementType, et.ElementType, inferences) {
					debugPrintf("// [TryInfer] Tuple element %d failed inference\n", i)
					return false
				}
			}
			debugPrintf("// [TryInfer] All tuple elements matched array element type\n")
			return true
		}
		return false

	case *types.TupleType:
		return c.tryInferTuple(checkType, et, inferences)

	case *types.TemplateLiteralType:
		var names []string
		if collectInferTypeNames(et, &names, map[types.Type]bool{}); len(names) == 0 {
			return c.rel.IsAssignable(checkType, extendsType)
		}
		return c.tryInferTemplate(checkType, et, inferences)

	case *types.ReadonlyType:
		// A mutable array or tuple matches a readonly pattern too.
		if !types.IsReadonlyArrayLike(et) {
			return c.rel.IsAssignable(checkType, extendsType)
		}
		if ro, ok := checkType.(*types.ReadonlyType); ok {
			checkType = ro.InnerType
		}
		return c.tryInferTypes(checkType, et.InnerType, inferences)

	default:
		// For other types, check if they're structurally compatible
		return c.rel.IsAssignable(checkType, extendsType)
	}
}

// sameGeneric reports whether a and b are instances of one generic.
func sameGeneric(a, b *types.ObjectType) bool {
	return a.Instantiates != nil && a.Instantiates == b.Instantiates
}

// tryInferArguments infers from the type arguments args of an instance of a
// generic those of pattern, another instance of it.
func (c *Checker) tryInferArguments(args, pattern []types.Type, inferences map[string]types.Type) bool {
	if len(args) != len(pattern) {
		return false
	}
	found := maps.Clone(inferences)
	for i := range pattern {
		if !c.tryInferTypes(args[i], pattern[i], found) {
			return false
		}
	}
	maps.Copy(inferences, found)
	return true
}

// tryInferUnionPattern matches checkType against a union pattern holding
// `infer` placeholders, as tsc's inferToMultipleTypes does: each member of
// checkType is matched against the pattern's other members first, and what
// none of them match goes to a naked `infer X` (`Promise<infer X> | infer X`
// against { id: string } gives X = { id: string }). handled is false for a
// union without placeholders, which relates by assignability.
func (c *Checker) tryInferUnionPattern(checkType types.Type, pattern *types.UnionType, inferences map[string]types.Type) (matched, handled bool) {
	var names []string
	collectInferTypeNames(pattern, &names, map[types.Type]bool{})
	if len(names) == 0 {
		return false, false
	}
	var naked *types.InferType
	var others, plain []types.Type
	for _, m := range pattern.Types {
		if it, ok := m.(*types.InferType); ok && naked == nil {
			naked = it
			continue
		}
		var held []string
		if collectInferTypeNames(m, &held, map[types.Type]bool{}); len(held) == 0 {
			plain = append(plain, m)
			continue
		}
		others = append(others, m)
	}
	// The members with placeholders first: matching Subscribable<string>
	// with the second of Subscribable<infer T> | Subscribable<never> would
	// leave T without an inference.
	others = append(others, plain...)
	sources := []types.Type{checkType}
	if u, ok := checkType.(*types.UnionType); ok {
		sources = u.Types
	}
	var unmatched []types.Type
	for _, src := range sources {
		found := false
		for _, m := range others {
			scratch := maps.Clone(inferences)
			if c.tryInferTypes(src, m, scratch) {
				maps.Copy(inferences, scratch)
				found = true
				break
			}
		}
		if !found {
			unmatched = append(unmatched, src)
		}
	}
	if len(unmatched) == 0 {
		return true, true
	}
	if naked == nil {
		return false, true
	}
	return c.tryInferTypes(types.NewUnionType(unmatched...), naked, inferences), true
}

// tryInferTuple matches checkType against a tuple pattern element by
// element, the pattern's rest (`...infer Tail`) taking what is left as a
// tuple: [A, B] against [infer H, ...infer T] gives H = A, T = [B].
func (c *Checker) tryInferTuple(checkType types.Type, et *types.TupleType, inferences map[string]types.Type) bool {
	optional := func(t *types.TupleType, i int) bool { return i < len(t.OptionalElements) && t.OptionalElements[i] }
	var src *types.TupleType
	switch ct := checkType.(type) {
	case *types.TupleType:
		src = ct
	case *types.ArrayType:
		src = &types.TupleType{RestElementType: ct}
	default:
		return c.rel.IsAssignable(checkType, et)
	}
	if len(et.Trailing) > 0 {
		// [...infer I, X] matches X against the last element.
		head, pattern, pairs, ok := et.WithoutTrailing(src)
		if !ok {
			return false
		}
		for _, p := range pairs {
			if !c.tryInferTypes(p[0], p[1], inferences) {
				return false
			}
		}
		src, et = head, pattern
	}
	n := len(et.ElementTypes)
	for i := 0; i < n; i++ {
		if i >= len(src.ElementTypes) {
			if !optional(et, i) {
				return false
			}
			continue
		}
		if optional(src, i) && !optional(et, i) {
			return false
		}
		if !c.tryInferTypes(src.ElementTypes[i], et.ElementTypes[i], inferences) {
			return false
		}
	}
	var remaining []types.Type
	var remainingOptional []bool
	if len(src.ElementTypes) > n {
		remaining = src.ElementTypes[n:]
		if len(src.OptionalElements) > n {
			remainingOptional = src.OptionalElements[n:]
		}
	}
	if et.RestElementType == nil {
		return len(remaining) == 0 && src.RestElementType == nil
	}
	rest := src.RestElementType
	if len(remaining) > 0 || rest == nil {
		rest = &types.TupleType{ElementTypes: remaining, OptionalElements: remainingOptional, RestElementType: src.RestElementType}
	}
	return c.tryInferTypes(rest, et.RestElementType, inferences)
}

// tryInferFromFunctionTypes handles function type inference
func (c *Checker) tryInferFromFunctionTypes(checkSig, extendsSig *types.Signature, inferences map[string]types.Type) bool {
	debugPrintf("// [TryInferFunc] === Function inference ===\n")

	// Add nil checks to prevent panic
	if checkSig == nil || extendsSig == nil {
		debugPrintf("// [TryInferFunc] One of the signatures is nil\n")
		return false
	}

	// Check for nil return types
	if checkSig.ReturnType == nil {
		debugPrintf("// [TryInferFunc] Check return type is nil\n")
		return false
	}
	if extendsSig.ReturnType == nil {
		debugPrintf("// [TryInferFunc] Extends return type is nil\n")
		return false
	}

	// A generic source signature is read with its type parameters at their
	// constraints (unknown when unconstrained), as tsc's getErasedSignature
	// ... instantiation for `infer` does: InstanceType<typeof Resp> of
	// `class Resp<Q>` is Resp<unknown>.
	// A generic pattern (Obs<infer V>'s map<U> against map<U>) matches it
	// parameter for parameter instead.
	if len(checkSig.TypeParameters) > 0 && len(extendsSig.TypeParameters) == 0 {
		substitution := make(map[string]types.Type, len(checkSig.TypeParameters))
		for _, tp := range checkSig.TypeParameters {
			if tp.Constraint != nil && tp.Constraint != types.Any {
				constraint := tp.Constraint
				if ref, ok := constraint.(*types.GenericTypeAliasForwardReference); ok {
					if inst := c.instantiateAliasReference(ref); inst != nil {
						constraint = inst
					} else {
						// FIXME: an alias not declared yet (an import
						// cycle) erases to any rather than to itself.
						constraint = types.Any
					}
				}
				substitution[tp.Name] = constraint
			} else {
				substitution[tp.Name] = types.Unknown
			}
		}
		erased := *checkSig
		erased.TypeParameters = nil
		erased.ReturnType = c.substituteTypes(checkSig.ReturnType, substitution)
		erased.ParameterTypes = make([]types.Type, len(checkSig.ParameterTypes))
		for i, p := range checkSig.ParameterTypes {
			erased.ParameterTypes[i] = c.substituteTypes(p, substitution)
		}
		if checkSig.RestParameterType != nil {
			erased.RestParameterType = c.substituteTypes(checkSig.RestParameterType, substitution)
		}
		checkSig = &erased
	}
	if checkerDebug {
		debugPrintf("// [TryInferFunc] Check return: %s\n", checkSig.ReturnType.String())
	}
	if checkerDebug {
		debugPrintf("// [TryInferFunc] Extends return: %s\n", extendsSig.ReturnType.String())
	}
	// Try to infer from return type
	if !c.tryInferTypes(checkSig.ReturnType, extendsSig.ReturnType, inferences) {
		debugPrintf("// [TryInferFunc] Return type inference failed\n")
		return false
	}
	debugPrintf("// [TryInferFunc] Return type inference succeeded\n")

	// Try to infer from parameter types
	if checkerDebug {
		debugPrintf("// [TryInferFunc] Check params: %d, Extends params: %d\n", len(checkSig.ParameterTypes), len(extendsSig.ParameterTypes))
	}
	if extendsSig.RestParameterType == nil && requiredParameters(checkSig) > len(extendsSig.ParameterTypes) {
		return false // called as the pattern is, it would miss an argument
	}
	if checkSig.ThisType != nil && extendsSig.ThisType != nil && !c.inferFromParameter(checkSig, extendsSig, checkSig.ThisType, extendsSig.ThisType, inferences) {
		return false
	}
	minParams := len(checkSig.ParameterTypes)
	if len(extendsSig.ParameterTypes) < minParams {
		minParams = len(extendsSig.ParameterTypes)
	}

	for i := 0; i < minParams; i++ {
		// Add nil checks for parameter types
		if checkSig.ParameterTypes[i] == nil || extendsSig.ParameterTypes[i] == nil {
			debugPrintf("// [TryInferFunc] Parameter %d type is nil\n", i)
			return false
		}
		if checkerDebug {
			debugPrintf("// [TryInferFunc] Inferring param %d: %s -> %s\n", i, checkSig.ParameterTypes[i].String(), extendsSig.ParameterTypes[i].String())
		}
		if !c.inferFromParameter(checkSig, extendsSig, checkSig.ParameterTypes[i], extendsSig.ParameterTypes[i], inferences) {
			debugPrintf("// [TryInferFunc] Parameter %d inference failed\n", i)
			return false
		}
	}
	debugPrintf("// [TryInferFunc] All parameters inferred successfully\n")

	// NEW: Handle rest parameter inference
	// This is crucial for Parameters<T> utility type
	if extendsSig.RestParameterType != nil {
		if checkerDebug {
			debugPrintf("// [TryInferFunc] Rest parameter inference needed. Extends rest type: %s\n", extendsSig.RestParameterType.String())
		}
		// For Parameters<T>, we want to infer the parameter types as a tuple
		// The extends pattern is (...args: infer P) => any where P should be the parameter tuple

		// Create a tuple from ALL function parameters (both regular and rest)
		var allParamTypes []types.Type
		var optionalElements []bool
		var restElementType types.Type

		// Add all regular parameters first
		allParamTypes = append(allParamTypes, checkSig.ParameterTypes...)

		// Mark optional parameters
		if checkSig.OptionalParams != nil {
			// Extend optionalElements to match the length of allParamTypes
			optionalElements = make([]bool, len(allParamTypes))
			copy(optionalElements, checkSig.OptionalParams)
		} else {
			optionalElements = make([]bool, len(allParamTypes))
		}

		// If there's a rest parameter, handle it as a rest element type
		if checkSig.RestParameterType != nil {
			// For Parameters<T>, the rest parameter type (e.g., number[])
			// becomes the rest element type in the tuple
			// So f(...rest: number[]) -> [...number[]]
			restElementType = checkSig.RestParameterType
		}

		// Create tuple type from all parameters
		tupleType := &types.TupleType{
			ElementTypes:     allParamTypes,
			OptionalElements: optionalElements,
			RestElementType:  restElementType,
		}
		// A tuple-typed rest parameter spreads into the list: the
		// parameters of `(...args: [a: A]) => void` are [a: A], not [...[A]].
		if restTuple, ok := restElementType.(*types.TupleType); ok {
			if len(allParamTypes) == 0 {
				tupleType = restTuple
			} else {
				tupleType.ElementTypes = append(slices.Clip(allParamTypes), restTuple.ElementTypes...)
				restOptional := restTuple.OptionalElements
				if len(restOptional) < len(restTuple.ElementTypes) {
					restOptional = append(slices.Clone(restOptional), make([]bool, len(restTuple.ElementTypes)-len(restOptional))...)
				}
				tupleType.OptionalElements = append(slices.Clip(optionalElements), restOptional...)
				tupleType.RestElementType = restTuple.RestElementType
			}
		}
		if checkerDebug {
			debugPrintf("// [TryInferFunc] Created tuple: %s\n", tupleType.String())
		}

		if !c.tryInferTypes(tupleType, extendsSig.RestParameterType, inferences) {
			debugPrintf("// [TryInferFunc] Rest parameter inference failed\n")
			return false
		}
	}

	return true
}

// inferFromParameter matches a parameter of the signature check against the
// pattern's. Where nothing is inferred the pattern's has to be assignable to
// it, as parameters are compared (`(...args: never) => any` takes every
// function), or for a method the other way round.
func (c *Checker) inferFromParameter(checkSig, extendsSig *types.Signature, check, extends types.Type, inferences map[string]types.Type) bool {
	var names []string
	collectInferTypeNames(extends, &names, map[types.Type]bool{})
	if len(names) > 0 {
		return c.tryInferTypes(check, extends, inferences)
	}
	return c.rel.IsAssignable(extends, check) ||
		(checkSig.IsMethodDecl || extendsSig.IsMethodDecl) && c.rel.IsAssignable(check, extends)
}

// requiredParameters is the number of arguments a call of sig needs.
func requiredParameters(sig *types.Signature) int {
	n := len(sig.ParameterTypes)
	for n > 0 && n <= len(sig.OptionalParams) && sig.OptionalParams[n-1] {
		n--
	}
	return n
}

// fillInferences gives the `infer X` of a matched pattern that got nothing to
// infer from what tsc does: their constraint, or unknown.
func fillInferences(pattern types.Type, inferences map[string]types.Type) {
	forEachInferType(pattern, map[types.Type]bool{}, func(it *types.InferType) {
		if _, found := inferences[it.TypeParameter]; found {
			return
		}
		switch {
		case it.Extends != nil:
			inferences[it.TypeParameter] = it.Extends
		case it.Constraint != nil:
			inferences[it.TypeParameter] = it.Constraint
		default:
			inferences[it.TypeParameter] = types.Unknown
		}
	})
}

// substituteInferredTypes substitutes inferred types into the target type
func (c *Checker) substituteInferredTypes(targetType types.Type, inferences map[string]types.Type) types.Type {
	if targetType == nil || len(inferences) == 0 {
		return targetType
	}
	if it, ok := targetType.(*types.InferType); ok {
		if inferred, found := inferences[it.TypeParameter]; found {
			return inferred
		}
		return targetType
	}
	keyed := make(map[string]types.Type, len(inferences))
	for name, t := range inferences {
		keyed[inferKey(name)] = t
	}
	return c.substituteTypes(targetType, keyed)
}

// awaitsInference reports whether ref's arguments mention an enclosing
// conditional's `infer` placeholders: a true branch's Recs<Tl, H['r'] & Acc>
// waits for Tl and H, since expanded now its own `infer H` would capture
// the enclosing one.
func awaitsInference(ref *types.GenericTypeAliasForwardReference) bool {
	for _, arg := range ref.TypeArguments {
		if len(inferNamesNear(arg, 0, nil, true, anyInfer)) > 0 {
			return true
		}
	}
	return false
}

func anyInfer(*types.InferType) bool      { return true }
func ownInfer(it *types.InferType) bool   { return !it.Outer }
func outerInfer(it *types.InferType) bool { return it.Outer }

// inferNamesNear lists the `infer` placeholders t holds near its surface
// (through unions, intersections, tuples, indexed accesses, alias
// arguments and small object patterns), without walking whole type graphs
// as collectInferTypeNames does. first stops at the first one. Only those
// pick accepts count.
func inferNamesNear(t types.Type, depth int, names []string, first bool, pick func(*types.InferType) bool) []string {
	if t == nil || depth > 6 || first && len(names) > 0 {
		return names
	}
	next := func(u types.Type) { names = inferNamesNear(u, depth+1, names, first, pick) }
	switch tt := t.(type) {
	case *types.InferType:
		if pick(tt) {
			names = append(names, tt.TypeParameter)
		}
	case *types.ArrayType:
		next(tt.ElementType)
	case *types.ReadonlyType:
		next(tt.InnerType)
	case *types.UnionType:
		for _, m := range tt.Types {
			next(m)
		}
	case *types.IntersectionType:
		for _, m := range tt.Types {
			next(m)
		}
	case *types.TupleType:
		for _, m := range tt.ElementTypes {
			next(m)
		}
		next(tt.RestElementType)
		for _, m := range tt.VariadicTypes() {
			next(m)
		}
		for _, m := range tt.Trailing {
			next(m)
		}
	case *types.IndexedAccessType:
		next(tt.ObjectType)
		next(tt.IndexType)
	case *types.KeyofType:
		next(tt.OperandType)
	case *types.GenericTypeAliasForwardReference:
		for _, a := range tt.TypeArguments {
			next(a)
		}
	case *types.InstantiatedType:
		for _, a := range tt.TypeArguments {
			next(a)
		}
	case *types.ObjectType:
		if tt.OnlyArgumentsMention() {
			for _, a := range tt.GenericArgs {
				next(a)
			}
			return names
		}
		if _, _, lazy := tt.LazySource(); lazy || len(tt.Props()) > 16 {
			return names
		}
		for _, p := range tt.Props() {
			next(p)
		}
		for _, a := range tt.GenericArgs {
			next(a)
		}
	}
	return names
}

// shadowOwnInfers is substitution without the inferred values of the infer
// names extendsType declares, or nil when it substitutes none of them.
func shadowOwnInfers(extendsType types.Type, substitution map[string]types.Type) map[string]types.Type {
	var names []string
	for key := range substitution {
		if strings.HasPrefix(key, "infer:") {
			names = append(names, key)
			break
		}
	}
	if len(names) == 0 {
		return nil
	}
	names = inferNamesNear(extendsType, 0, names[:0], false, ownInfer)
	var shadowed map[string]types.Type
	for _, name := range names {
		if _, ok := substitution[inferKey(name)]; !ok {
			continue
		}
		if shadowed == nil {
			shadowed = make(map[string]types.Type, len(substitution))
			for k, v := range substitution {
				shadowed[k] = v
			}
		}
		delete(shadowed, inferKey(name))
	}
	return shadowed
}

// inferKey is the substitution key that replaces `infer name` (a type
// parameter's name never has the colon): the true branch's { v: U } is
// instantiated like any other type.
func inferKey(name string) string { return "infer:" + name }

// substituteMappedType substitutes type arguments into a mapped type
func (c *Checker) substituteMappedType(mappedType *types.MappedType, typeParams []*types.TypeParameter, typeArgs []types.Type) *types.MappedType {
	if mappedType == nil || len(typeParams) != len(typeArgs) {
		return mappedType
	}

	// Create substitution map
	substitutions := make(map[string]types.Type)
	for i, param := range typeParams {
		if i < len(typeArgs) {
			substitutions[param.Name] = typeArgs[i]
		}
	}

	// Substitute in constraint type
	substitutedConstraint := c.substituteInType(mappedType.ConstraintType, substitutions)

	// Substitute in value type
	substitutedValue := c.substituteInType(mappedType.ValueType, substitutions)

	var substitutedName types.Type
	if mappedType.NameType != nil {
		substitutedName = c.substituteInType(mappedType.NameType, substitutions)
	}

	var substitutedModifiers types.Type
	if mappedType.ModifiersType != nil {
		substitutedModifiers = c.substituteInType(mappedType.ModifiersType, substitutions)
	}

	return &types.MappedType{
		TypeParameter:    mappedType.TypeParameter,
		ConstraintType:   substitutedConstraint,
		ValueType:        substitutedValue,
		NameType:         substitutedName,
		ReadonlyModifier: mappedType.ReadonlyModifier,
		OptionalModifier: mappedType.OptionalModifier,
		ModifiersType:    substitutedModifiers,
	}
}

// waitsForTypeParameter reports whether t is keyof a type parameter, or a
// conditional type whose check or extends side is a type parameter or waits
// for one, so that no conditional checking it can be decided yet.
// genericParamsOf names the type parameters the sides of a conditional hold
// in their structure: tuple and array elements, union and intersection
// members, the members of object type literals, and the type arguments of
// interfaces.
func genericParamsOf(sides ...types.Type) map[string]bool {
	params := map[string]bool{}
	seen := map[types.Type]bool{}
	own := map[*types.TypeParameter]bool{}
	inSignature := 0
	var walk func(t types.Type, depth int)
	// What a generic signature mentions, other than its own type parameters:
	// `<T>() => T extends L ? 1 : 2` waits for L.
	walkSignatures := func(sigs []*types.Signature, depth int) {
		inSignature++
		defer func() { inSignature-- }()
		for _, sig := range sigs {
			if len(sig.TypeParameters) == 0 {
				continue
			}
			for _, tp := range sig.TypeParameters {
				own[tp] = true
			}
			for _, p := range sig.ParameterTypes {
				walk(p, depth+1)
			}
			walk(sig.RestParameterType, depth+1)
			walk(sig.ReturnType, depth+1)
		}
	}
	walk = func(t types.Type, depth int) {
		if t == nil || depth > 6 || seen[t] {
			return
		}
		seen[t] = true
		if inSignature == 0 {
			switch t.(type) {
			case *types.ConditionalType, *types.KeyofType, *types.IndexedAccessType:
				return // sideWaits judges these
			}
		}
		switch tt := t.(type) {
		case *types.TypeParameterType:
			if tt.Parameter != nil && !own[tt.Parameter] {
				params[tt.Parameter.Name] = true
			}
		case *types.ConditionalType:
			walk(tt.CheckType, depth+1)
			walk(tt.ExtendsType, depth+1)
			walk(tt.TrueType, depth+1)
			walk(tt.FalseType, depth+1)
		case *types.KeyofType:
			walk(tt.OperandType, depth+1)
		case *types.IndexedAccessType:
			walk(tt.ObjectType, depth+1)
			walk(tt.IndexType, depth+1)
		case *types.TupleType:
			for _, e := range tt.ElementTypes {
				walk(e, depth+1)
			}
			walk(tt.RestElementType, depth+1)
			for _, e := range tt.VariadicTypes() {
				walk(e, depth+1)
			}
			for _, e := range tt.Trailing {
				walk(e, depth+1)
			}
		case *types.ArrayType:
			walk(tt.ElementType, depth+1)
		case *types.ReadonlyType:
			walk(tt.InnerType, depth+1)
		case *types.UnionType:
			for _, m := range tt.Types {
				walk(m, depth+1)
			}
		case *types.IntersectionType:
			for _, m := range tt.Types {
				walk(m, depth+1)
			}
		case *types.ObjectType:
			typeWalkVisits.Add(1)
			if tt.OnlyArgumentsMention() {
				for _, a := range tt.GenericArgs {
					walk(a, depth+1)
				}
				return
			}
			// (The members of a type literal are looked at even when its
			// substitution has not been carried out yet: the `{ t: K }` of
			// Extract<E, { t: K }> in an alias applied to another K.)
			if tt.ClassMeta != nil || isLazyBeyondSignatures(tt) && (tt.IsInterface || tt.GenericName != "") || len(tt.Bases()) > 0 {
				return
			}
			for _, name := range types.SortedPropertyNames(tt.Props()) {
				walk(tt.Props()[name], depth+1)
			}
			walkSignatures(tt.CallSigs(), depth)
			walkSignatures(tt.ConstructSigs(), depth)
		}
	}
	for _, side := range sides {
		walk(side, 0)
	}
	return params
}

// holdsParamsInConditions reports whether t is a function type returning a
// conditional type whose extends type waits for type parameters other than the
// function's own: `<T>() => T extends X ? 1 : 2`. Two of those relate only if
// what they extend is identical, so with X as any they do not, whatever X
// turns out to be. tsc has no such half instantiated form to judge: it
// instantiates from the declaration with all arguments at once.
func holdsParamsInConditions(t types.Type) bool {
	fn, ok := t.(*types.ObjectType)
	if !ok || isLazyBeyondSignatures(fn) {
		return false
	}
	return slices.ContainsFunc(fn.CallSigs(), func(sig *types.Signature) bool {
		ct, ok := sig.ReturnType.(*types.ConditionalType)
		if !ok || len(sig.TypeParameters) == 0 {
			return false
		}
		params := genericParamsOf(ct.ExtendsType)
		for _, tp := range sig.TypeParameters {
			delete(params, tp.Name)
		}
		return len(params) > 0
	})
}

// isLazyBeyondSignatures reports whether t is a substitution not made yet of
// something other than a generic function type. That one is cheap to make, and
// what its signature mentions must not depend on whether somebody has made it.
func isLazyBeyondSignatures(t *types.ObjectType) bool {
	source, _, lazy := t.LazySource()
	if !lazy {
		return false
	}
	if source == nil || source.ClassMeta != nil || len(source.Bases()) > 0 {
		return true
	}
	if _, _, nested := source.LazySource(); nested {
		return true
	}
	generic := func(sig *types.Signature) bool { return len(sig.TypeParameters) > 0 }
	return len(source.Props()) > 0 || !slices.ContainsFunc(source.CallSigs(), generic) && !slices.ContainsFunc(source.ConstructSigs(), generic)
}

// hasGenericKeyof reports whether t is, or is a union or intersection
// holding, keyof of a generic type: a type parameter, a mapped type over
// keyof one, or an indexed access not known yet.
func hasGenericKeyof(t types.Type, depth int) bool {
	if depth > 8 {
		return false
	}
	switch tt := t.(type) {
	case *types.KeyofType:
		switch op := tt.OperandType.(type) {
		case *types.TypeParameterType:
			return true
		case *types.IndexedAccessType:
			return indexedAccessWaits(op)
		case *types.MappedType:
			if k, ok := op.ConstraintType.(*types.KeyofType); ok {
				return hasGenericKeyof(k, depth+1)
			}
			_, isParam := op.ConstraintType.(*types.TypeParameterType)
			return isParam
		case *types.ConditionalType:
			return waitsForTypeParameter(op, depth+1)
		}
	case *types.IntersectionType:
		for _, m := range tt.Types {
			if hasGenericKeyof(m, depth+1) {
				return true
			}
		}
	case *types.UnionType:
		for _, m := range tt.Types {
			if hasGenericKeyof(m, depth+1) {
				return true
			}
		}
	}
	return false
}

// indexedAccessWaits reports whether T[K] is not known yet: its object or
// index is a type parameter, its index the keys of one, or an `infer` variable not inferred yet, possibly
// through further indexed accesses (`$Value['_def']['type']`).
func indexedAccessWaits(ia *types.IndexedAccessType) bool {
	for depth := 0; ia != nil && depth < 16; depth++ {
		if _, idxIsParam := ia.IndexType.(*types.TypeParameterType); idxIsParam || hasGenericKeyof(ia.IndexType, 0) || waitsForTypeParameter(ia.IndexType, 0) {
			return true
		}
		switch obj := ia.ObjectType.(type) {
		case *types.TypeParameterType, *types.InferType:
			return true
		case *types.IndexedAccessType:
			ia = obj
			continue
		case *types.ConditionalType:
			return waitsForTypeParameter(obj, 0)
		}
		return false
	}
	return false
}

// sideWaits reports whether side, what a conditional type checks or (isCheck
// false) checks against, is not known until a type parameter in it is.
func sideWaits(side types.Type, isCheck bool) bool {
	switch st := side.(type) {
	case *types.TypeParameterType:
		return true
	case *types.InferType:
		// An enclosing conditional's `infer X` not inferred yet (a
		// recursive alias in its true branch) is a type parameter too.
		return isCheck
	case *types.StringMappingType:
		// Lowercase<S & string> waits for S as well.
		if types.IsGenericStringType(st.Type) {
			return true
		}
	case *types.IndexedAccessType:
		if indexedAccessWaits(st) {
			return true
		}
	case *types.TemplateLiteralType:
		// `${Code}` as well.
		if slices.ContainsFunc(st.Parts, func(p types.TemplateLiteralPart) bool {
			if p.IsLiteral || p.Type == nil {
				return false
			}
			_, isInfer := p.Type.(*types.InferType)
			return isInfer && isCheck || types.IsGenericStringType(p.Type) || waitsForTypeParameter(p.Type, 0)
		}) {
			return true
		}
	}
	// keyof T is not known until T is, and neither is a conditional
	// still waiting for such a type (trpc's ValidateShape is
	// `Exclude<keyof TActual, keyof TExpected> extends never`), nor keyof A &
	// keyof B with B generic (tRPC's ProtectedIntersection over a mapped type
	// of T).
	return waitsForTypeParameter(side, 0) || hasGenericKeyof(side, 0)
}

func waitsForTypeParameter(t types.Type, depth int) bool {
	if depth > 8 {
		return false
	}
	switch tt := t.(type) {
	case *types.KeyofType:
		_, isParam := tt.OperandType.(*types.TypeParameterType)
		return isParam
	case *types.UnionType:
		// Extract<"a" | "b", keyof M>, distributed over "a" | "b".
		return slices.ContainsFunc(tt.Types, func(m types.Type) bool { return waitsForTypeParameter(m, depth+1) })
	case *types.IntersectionType:
		return slices.ContainsFunc(tt.Types, func(m types.Type) bool { return waitsForTypeParameter(m, depth+1) })
	case *types.ConditionalType:
		return partWaits(tt.CheckType, depth) || partWaits(tt.ExtendsType, depth)
	}
	return false
}

// partWaits reports whether side, a side of a conditional type or an element
// of a tuple there, waits for a type parameter.
func partWaits(side types.Type, depth int) bool {
	if _, isParam := side.(*types.TypeParameterType); isParam || waitsForTypeParameter(side, depth+1) || hasGenericKeyof(side, 0) {
		return true
	}
	// `S[k] extends { … }` waits for k: NoUndefined<output<S[k]>>.
	if ia, ok := side.(*types.IndexedAccessType); ok && indexedAccessWaits(ia) {
		return true
	}
	// `[Exclude<U, L>] extends [never]` waits for U.
	if tuple, ok := side.(*types.TupleType); ok && slices.ContainsFunc(tuple.ElementTypes, func(e types.Type) bool { return partWaits(e, depth+1) }) {
		return true
	}
	// expect-type's IsAny<Actual> is `[Actual] extends [Secret]`.
	return len(genericParamsOf(side)) > 0
}

// evaluateConditionalType evaluates a conditional type after substitution.
// It distributes over union check types (TypeScript's distributive conditional types).
// For example, Exclude<"a" | "b" | "c", "b"> distributes as:
//
//	("a" extends "b" ? never : "a") | ("b" extends "b" ? never : "b") | ("c" extends "b" ? never : "c")
//	= "a" | never | "c" = "a" | "c"
func (c *Checker) evaluateConditionalType(checkType, extendsType, trueType, falseType types.Type) types.Type {
	defer c.suspendIndexedConstraint()()
	// Handle KeyofType in checkType: expand to union of literal keys
	if keyofType, ok := checkType.(*types.KeyofType); ok {
		if objType, ok := keyofType.OperandType.(*types.ObjectType); ok {
			var keyTypes []types.Type
			for propName := range objType.Props() {
				keyTypes = append(keyTypes, objType.KeyType(propName))
			}
			if len(keyTypes) > 0 {
				checkType = types.NewUnionType(keyTypes...)
			}
		}
	}

	// Distributive conditional types: distribute over union check types
	if unionCheck, ok := checkType.(*types.UnionType); ok {
		var resultTypes []types.Type
		for _, member := range unionCheck.Types {
			result := c.computeConditionalType(member, extendsType, trueType, falseType)
			if result == nil {
				return &types.ConditionalType{CheckType: checkType, ExtendsType: extendsType, TrueType: trueType, FalseType: falseType}
			}
			if result != types.Never {
				resultTypes = append(resultTypes, result)
			}
		}
		if len(resultTypes) == 0 {
			return types.Never
		}
		return types.NewUnionType(resultTypes...)
	}

	// Non-union: evaluate directly; a conditional that cannot be decided
	// yet stays one.
	if result := c.computeConditionalType(checkType, extendsType, trueType, falseType); result != nil {
		return result
	}
	return &types.ConditionalType{CheckType: checkType, ExtendsType: extendsType, TrueType: trueType, FalseType: falseType}
}

// substituteInType performs type substitution based on a substitution map
func (c *Checker) substituteInType(typ types.Type, substitutions map[string]types.Type) types.Type {
	if typ == nil {
		return nil
	}

	switch t := typ.(type) {
	case *types.StringMappingType:
		return types.NewStringMappingType(t.Kind, c.substituteInType(t.Type, substitutions))
	case *types.TypeParameterType:
		if t.Parameter != nil {
			if replacement, exists := substitutions[t.Parameter.Name]; exists {
				return replacement
			}
		}
		return typ

	case *types.ArrayType:
		return &types.ArrayType{
			ElementType: c.substituteInType(t.ElementType, substitutions),
		}

	case *types.TupleType:
		if t.Variadic != nil {
			return t.MapVariadic(func(e types.Type) types.Type { return c.substituteInType(e, substitutions) }, c.resolveSpread)
		}
		elementTypes := make([]types.Type, len(t.ElementTypes))
		for i, elementType := range t.ElementTypes {
			elementTypes[i] = c.substituteInType(elementType, substitutions)
		}
		return &types.TupleType{
			ElementTypes:     elementTypes,
			OptionalElements: append([]bool(nil), t.OptionalElements...),
			RestElementType:  c.substituteInType(t.RestElementType, substitutions),
			Trailing:         types.MapTypes(t.Trailing, func(e types.Type) types.Type { return c.substituteInType(e, substitutions) }),
		}

	case *types.ObjectType:
		return cloneObjectTypeWithTypes(t, func(member types.Type) types.Type {
			return c.substituteInType(member, substitutions)
		})

	case *types.KeyofType:
		substitutedOperand := c.substituteInType(t.OperandType, substitutions)
		return &types.KeyofType{OperandType: substitutedOperand}

	case *types.IndexedAccessType:
		substitutedObject := c.substituteInType(t.ObjectType, substitutions)
		substitutedIndex := c.substituteInType(t.IndexType, substitutions)
		return &types.IndexedAccessType{
			ObjectType: substitutedObject,
			IndexType:  substitutedIndex,
		}

	case *types.ConditionalType:
		substitutedCheck := c.substituteInType(t.CheckType, substitutions)
		substitutedExtends := c.substituteInType(t.ExtendsType, substitutions)
		substitutedTrue := c.substituteInType(t.TrueType, substitutions)
		substitutedFalse := c.substituteInType(t.FalseType, substitutions)
		// After substitution, try to evaluate the conditional type
		// This handles Exclude<keyof T, K> by distributing over the union
		return c.evaluateConditionalType(substitutedCheck, substitutedExtends, substitutedTrue, substitutedFalse)

	case *types.UnionType:
		substitutedMembers := make([]types.Type, len(t.Types))
		for i, member := range t.Types {
			substitutedMembers[i] = c.substituteInType(member, substitutions)
		}
		return types.NewUnionType(substitutedMembers...)

	default:
		return typ
	}
}

// resolveTemplateLiteralTypeExpression resolves a template literal type expression to a TemplateLiteralType
func (c *Checker) resolveTemplateLiteralTypeExpression(node *parser.TemplateLiteralTypeExpression) types.Type {
	if node == nil || len(node.Parts) == 0 {
		c.addError(node, "empty template literal type")
		return nil
	}

	var parts []types.TemplateLiteralPart

	for i, part := range node.Parts {
		if i%2 == 0 {
			// Even indices are string parts
			if stringPart, ok := part.(*parser.TemplateStringPart); ok {
				parts = append(parts, types.TemplateLiteralPart{
					IsLiteral: true,
					Literal:   stringPart.Value,
					Type:      nil,
				})
			} else {
				c.addError(node, "expected string part in template literal type")
				return nil
			}
		} else {
			// Odd indices are type expressions
			if typeExpr, ok := part.(parser.Expression); ok {
				resolvedType := c.resolveTypeAnnotation(typeExpr)
				if resolvedType == nil {
					// Error already reported by resolveTypeAnnotation
					return nil
				}
				parts = append(parts, types.TemplateLiteralPart{
					IsLiteral: false,
					Literal:   "",
					Type:      resolvedType,
				})
			} else {
				c.addError(node, "expected type expression in template literal type interpolation")
				return nil
			}
		}
	}

	// Try to compute the template literal type to a concrete string literal
	computedType := c.computeTemplateLiteralType(&types.TemplateLiteralType{Parts: parts})
	if computedType != nil {
		return computedType
	}

	return &types.TemplateLiteralType{
		Parts: parts,
	}
}

// substituteTypesPreservingInfer performs type substitution but preserves InferType nodes
func (c *Checker) substituteTypesPreservingInfer(typ types.Type, substitution map[string]types.Type) types.Type {
	return c.substituteTypesPreservingInferVisited(typ, substitution, make(map[types.Type]types.Type))
}

// substituteTypesPreservingInferVisited is substituteTypesPreservingInfer
// sharing the caller's substitution memo, so one instantiation copies each
// shared part once.
func (c *Checker) substituteTypesPreservingInferVisited(typ types.Type, substitution map[string]types.Type, visited map[types.Type]types.Type) types.Type {
	if typ == nil {
		return nil
	}

	switch t := typ.(type) {
	case *types.InferType:
		// Don't substitute infer types - they should remain as inference
		// placeholders - unless an enclosing conditional inferred it
		// (substituteInferredTypes; the nested one's own are shadowed).
		if replacement, ok := substitution[inferKey(t.TypeParameter)]; ok {
			return replacement
		}
		return typ

	case *types.TypeParameterType:
		// Substitute type parameters as normal
		if t.Parameter != nil {
			if replacement, found := substitution[t.Parameter.Name]; found {
				return replacement
			}
		}
		return typ

	case *types.ArrayType:
		// Recursively preserve infer in array element type
		substitutedElement := c.substituteTypesPreservingInferVisited(t.ElementType, substitution, visited)
		return &types.ArrayType{ElementType: substitutedElement}

	case *types.UnionType:
		// Recursively preserve infer in union members
		var substitutedTypes []types.Type
		for _, memberType := range t.Types {
			substituted := c.substituteTypesPreservingInferVisited(memberType, substitution, visited)
			substitutedTypes = append(substitutedTypes, substituted)
		}
		return types.NewUnionType(substitutedTypes...)

	case *types.ObjectType:
		// A callable with members besides its call signatures is copied by
		// the regular substitution, which keeps them.
		if len(t.CallSigs()) > 0 && (len(t.Props()) > 0 || len(t.ConstructSigs()) > 0 || len(t.IndexSigs()) > 0) {
			return c.substituteTypesWithVisited(typ, substitution, visited)
		}
		// For function types, recursively handle call signatures
		if len(t.CallSigs()) > 0 {
			// A callable may return itself (`type C = () => C`): the copy
			// is memoized before its signatures are substituted.
			if done, ok := visited[t]; ok && visited != nil {
				return done
			}
			newObj := types.NewObjectType()
			if visited != nil {
				visited[t] = newObj
			}
			newSigs := make([]*types.Signature, len(t.CallSigs()))
			for i, sig := range t.CallSigs() {
				// Substitute in signature parameters and return type while preserving infer
				newParamTypes := make([]types.Type, len(sig.ParameterTypes))
				for j, paramType := range sig.ParameterTypes {
					newParamTypes[j] = c.substituteTypesPreservingInferVisited(paramType, substitution, visited)
				}
				newReturnType := c.substituteTypesPreservingInferVisited(sig.ReturnType, substitution, visited)

				newSigs[i] = &types.Signature{
					TypeParameters:    sig.TypeParameters,
					OuterSubstitution: sig.OuterSubstitution,
					ParameterNames:    sig.ParameterNames,
					ParameterTypes:    newParamTypes,
					ReturnType:        newReturnType,
					OptionalParams:    sig.OptionalParams,
					IsVariadic:        sig.IsVariadic,
					StrictVariance:    sig.StrictVariance,
					ParamOfTypeParam:  sig.NoteReplacedParams(newParamTypes),
					IsMethodDecl:      sig.IsMethodDecl,
					RestParameterType: c.substituteTypesPreservingInferVisited(sig.RestParameterType, substitution, visited),
					ThisType:          c.substituteTypesPreservingInferVisited(sig.ThisType, substitution, visited),
					MentionsThis:      sig.MentionsThis,
				}
			}

			for _, sig := range newSigs {
				newObj.WithCallSignature(sig)
			}
			return newObj
		}
		// Its `infer` placeholders stay, as in any substitution without
		// inferences; what else it mentions is replaced.
		return c.substituteTypesWithVisited(typ, substitution, visited)

	default:
		// For other types, fall back to regular substitution
		return c.substituteTypesWithVisited(typ, substitution, visited)
	}
}

// resolveEnumMemberTypeExpression resolves qualified type access in type context:
// 'Color.Red', 'N.MyType', or arbitrarily deep 'A.B.C.D'.
// node.Object may be an *Identifier (simple name) or another *MemberExpression (chained).
func (c *Checker) resolveEnumMemberTypeExpression(node *parser.MemberExpression) types.Type {
	if checkerDebug {
		debugPrintf("// [Checker resolveEnumMemberType] Resolving %s.%s\n",
			node.Object.String(), node.Property.String())
	}

	memberIdent, ok := node.Property.(*parser.Identifier)
	if !ok {
		c.addError(node.Property, "enum member access requires identifier after '.'")
		return nil
	}
	memberName := memberIdent.Value

	// Resolve the object side to get the container type.
	var containerType types.Type
	switch obj := node.Object.(type) {
	case *parser.Identifier:
		c.resolvePendingNamespace(obj.Value)
		// Prefer the type env for NamespaceType. Enums live in the value env as
		// *types.EnumType (their type-env entry is the union of members, not EnumType).
		if t, found := c.env.ResolveType(obj.Value); found {
			if _, isNs := t.(*types.NamespaceType); isNs {
				containerType = t
			} else if ns := c.env.ResolveQualifier(obj.Value); ns != nil {
				containerType = ns
			}
		}
		if containerType == nil {
			if t, _, found := c.env.Resolve(obj.Value); found {
				containerType = t
			} else {
				c.addCannotFindNamespaceError(node.Object, c.env, obj.Value)
				return nil
			}
		}
	case *parser.MemberExpression:
		if ns := c.nestedNamespace(obj); ns != nil {
			containerType = ns
			break
		}
		containerType = c.resolveEnumMemberTypeExpression(obj)
		if containerType == nil {
			return nil
		}
	case *parser.ImportTypeExpression:
		ns := c.importTypeNamespace(obj)
		if ns == nil {
			return types.Any
		}
		containerType = ns
	default:
		c.addError(node.Object, "enum member access requires identifier before '.'")
		return nil
	}

	switch ct := containerType.(type) {
	case *types.NamespaceType:
		if member := c.namespaceMember(ct, memberName); member != nil {
			return member
		}
		if obj, ok := node.Object.(*parser.Identifier); ok && c.isLibGlobalValue(obj.Value) {
			// A lib namespace (Intl, ...) whose member Paserati does not model.
			return types.Any
		}
		c.addErrorWithCode(node.Property, errors.TS2694, fmt.Sprintf("Namespace '%s' has no exported member '%s'.", strings.NewReplacer("(", "", ")", "").Replace(node.Object.String()), memberName))
		return nil
	case *types.EnumType:
		memberType, exists := ct.Members[memberName]
		if !exists {
			c.addError(node.Property, fmt.Sprintf("property '%s' does not exist on enum %s", memberName, node.Object.String()))
			return nil
		}
		if checkerDebug {
			debugPrintf("// [Checker resolveEnumMemberType] Resolved %s.%s to %s\n",
				node.Object.String(), memberName, memberType.String())
		}
		return memberType
	default:
		// FIXME: a qualified name through an alias, class or other value
		// that is not a namespace here is unresolved; tsc resolves the
		// merged or aliased namespace (or reports TS2503/TS2833).
		return types.Any
	}
}

// overloadableCallSignatures returns the call signatures of a method type that
// can take part in an overload set (a plain callable object or a generic
// function), with a generic function's type parameters recorded on the
// signature itself.
func overloadableCallSignatures(t types.Type) ([]*types.Signature, bool) {
	switch tt := t.(type) {
	case *types.ObjectType:
		if tt.IsCallable() && len(tt.Props()) == 0 && len(tt.ConstructSigs()) == 0 {
			return tt.GetCallSignatures(), true
		}
	case *types.GenericType:
		if body, ok := tt.Body.(*types.ObjectType); ok && body.IsCallable() && len(body.Props()) == 0 && len(body.ConstructSigs()) == 0 {
			var out []*types.Signature
			for _, sig := range body.GetCallSignatures() {
				cp := *sig
				cp.TypeParameters = append([]*types.TypeParameter(nil), tt.TypeParameters...)
				out = append(out, &cp)
			}
			return out, true
		}
	}
	return nil, false
}

// isNumericIndexType reports whether t is `number` or a number literal.
func isNumericIndexType(t types.Type) bool {
	if t == types.Number {
		return true
	}
	lit, ok := t.(*types.LiteralType)
	return ok && (lit.Value.Type() == vm.TypeIntegerNumber || lit.Value.Type() == vm.TypeFloatNumber)
}

// walkTypeofPath follows the members of a `typeof a.b.c` path through the type
// of its first segment, reporting at node when a member is missing.
func (c *Checker) walkTypeofPath(node parser.Node, path []string, varType types.Type) (types.Type, bool) {
	for i := 1; i < len(path); i++ {
		seg := path[i]
		if class := c.openClasses[varType]; class != nil {
			varType = c.openClassMember(class, seg)
			continue
		}
		// A generic class's constructor is a GenericType; its static members live on the body.
		if generic, ok := varType.(*types.GenericType); ok {
			if body, isObj := generic.Body.(*types.ObjectType); isObj {
				varType = body
			}
		}
		switch t := varType.(type) {
		case *types.ObjectType:
			if prop, ok := t.EffectiveProperty(seg); ok {
				varType = prop
			} else {
				// FIXME: members a type query reaches through the prototype,
				// index signatures or symbol keys are not resolved here.
				return types.Any, true
			}
		case *types.NamespaceType:
			if prop, ok := t.ValueShape.Props()[seg]; ok {
				varType = prop
			} else if member := c.namespaceMember(t, seg); member != nil {
				varType = member
			} else {
				c.addErrorWithCode(node, errors.TS2694, fmt.Sprintf("Namespace '%s' has no exported member '%s'.", path[i-1], seg))
				return nil, false
			}
		default:
			if varType == types.Any {
				continue // `typeof anyValue.member` is any
			}
			c.addError(node, fmt.Sprintf("cannot access member '%s' on non-object type", seg))
			return nil, false
		}
	}

	return varType, true
}

// speculativeTypeofPath walks a deferred dotted typeof path without reporting;
// ok is false while a member is not known yet.
func (c *Checker) speculativeTypeofPath(path []string, varType types.Type) (result types.Type, ok bool) {
	ok = c.speculate(func() {
		result, _ = c.walkTypeofPath(&parser.Identifier{Token: &lexer.Token{}, Value: path[0]}, path, varType)
	})
	if result == nil {
		ok = false
	}
	return result, ok
}

// inferAsAny replaces `infer X` in a conditional's true branch with any.
func (c *Checker) inferAsAny(t types.Type) types.Type {
	switch tt := t.(type) {
	case *types.InferType:
		return types.Any
	case *types.ArrayType:
		return &types.ArrayType{ElementType: c.inferAsAny(tt.ElementType)}
	case *types.UnionType:
		members := make([]types.Type, len(tt.Types))
		for i, m := range tt.Types {
			members[i] = c.inferAsAny(m)
		}
		return types.NewUnionType(members...)
	}
	return t
}

// removeUndefinedMember drops `undefined` from a union (`-?` modifier).
func removeUndefinedMember(t types.Type) types.Type {
	union, ok := t.(*types.UnionType)
	if !ok {
		return t
	}
	var kept []types.Type
	for _, m := range union.Types {
		if m != types.Undefined {
			kept = append(kept, m)
		}
	}
	if len(kept) == len(union.Types) || len(kept) == 0 {
		return t
	}
	return types.NewUnionType(kept...)
}

// structuralObject reduces an object type, a mapped type that expands to one,
// or an intersection of those to a single object type, so a homomorphic
// mapped type over it (zod's flatten<T> = { [k in keyof T]: T[k] }) sees
// every property with its modifiers. An intersected property has the
// intersection of the member types and is optional only when every member
// that has it marks it optional.
func (c *Checker) structuralObject(t types.Type) (*types.ObjectType, bool) {
	switch tt := t.(type) {
	case *types.ObjectType:
		return tt, true
	case *types.MappedType:
		if expanded, ok := c.expandMappedType(tt).(*types.ObjectType); ok {
			return expanded, true
		}
	case *types.IntersectionType:
		for _, member := range tt.Types {
			if obj, ok := member.(*types.ObjectType); ok && obj.Incomplete() {
				return nil, false
			}
		}
		merged := types.NewObjectType()
		optional := map[string]bool{}
		readonly := map[string]bool{}
		for _, member := range tt.Types {
			obj, ok := c.structuralObject(c.withThisArgument(member, tt))
			if !ok {
				return nil, false
			}
			for _, name := range obj.PropertyNames() {
				prop := obj.Props()[name]
				if prev, exists := merged.Props()[name]; exists {
					// An optional member reads as T | undefined, so where
					// optionality differs the required side's type decides
					// whether undefined survives (tsc intersects the
					// declared types of the properties).
					if c.strictNullChecks && optional[name] != obj.OptionalProps()[name] {
						if optional[name] {
							prev = types.NewUnionType(prev, types.Undefined)
						} else {
							prop = types.NewUnionType(prop, types.Undefined)
						}
					}
					merged.SetProperty(name, types.NewIntersectionType(prev, prop))
					optional[name] = optional[name] && obj.OptionalProps()[name]
					readonly[name] = readonly[name] && obj.ReadOnlyProps()[name]
				} else {
					merged.SetProperty(name, prop)
					optional[name] = obj.OptionalProps()[name]
					readonly[name] = obj.ReadOnlyProps()[name]
				}
			}
			merged.Materialize()
			merged.IndexSignatures = append(merged.IndexSigs(), obj.IndexSigs()...)
			merged.Materialize()
			merged.CallSignatures = append(merged.CallSigs(), obj.CallSigs()...)
		}
		for name, opt := range optional {
			if opt {
				merged.OptionalProps()[name] = true
			}
		}
		for name, ro := range readonly {
			if ro {
				if merged.ReadOnlyProps() == nil {
					merged.Materialize()
					merged.ReadOnlyProperties = map[string]bool{}
				}
				merged.ReadOnlyProps()[name] = true
			}
		}
		return merged, true
	}
	return nil, false
}

// lookupTypeNoPending is ResolveType without side effects: nil when name is
// not (yet) a type.
func (c *Checker) lookupTypeNoPending(name string) types.Type {
	if t, ok := c.env.ResolveType(name); ok {
		return t
	}
	return nil
}

type genericInstKey struct {
	generic *types.GenericType
	args    string
}

// instantiationCache holds the instantiations of generics whose declarations
// are complete. The checkers of one program share it (a generic declared in
// one module is instantiated by every module importing it), so an entry is
// valid only while its generic's body is the one it was made from.
type instantiationCache struct {
	complete map[*types.GenericType]bool
	inst     map[genericInstKey]types.Type
	closed   map[*types.GenericType]bool // see genericClosed
	early    map[*types.GenericType][]earlyInstance
	// refilled holds the instances of each generic that the cache does not
	// hold, for refillInstances: those made before it was complete, and those
	// an instantiation of a class's constructor constructs.
	refilled map[*types.GenericType][]*types.ObjectType
	// awaiting counts, per interface (or generic interface's body), the
	// extends clauses not resolved yet; it has no entry once all are.
	awaiting map[*types.ObjectType]int
	// outside holds the generic interfaces waiting for a base that are
	// declared outside any generic scope: they are closed by construction.
	outside map[*types.GenericType]bool
	// lib holds the generics the built-ins declare.
	lib map[*types.GenericType]bool
}

// earlyInstance is an instantiation made before its generic's declaration
// was complete: `next(): Grow<Wrap<T>>` inside `interface Grow<T>` copies the
// body as declared so far. Once the declaration completes, the instance is
// refilled from the complete body.
type earlyInstance struct {
	obj          *types.ObjectType
	substitution map[string]types.Type
}

func newInstantiationCache() *instantiationCache {
	return &instantiationCache{
		complete: map[*types.GenericType]bool{},
		inst:     map[genericInstKey]types.Type{},
		closed:   map[*types.GenericType]bool{},
		early:    map[*types.GenericType][]earlyInstance{},
		refilled: map[*types.GenericType][]*types.ObjectType{},
		awaiting: map[*types.ObjectType]int{},
		outside:  map[*types.GenericType]bool{},
		lib:      map[*types.GenericType]bool{},
	}
}

// addLib records the generics the built-ins declare.
func (ic *instantiationCache) addLib(generics []*types.GenericType) {
	for _, g := range generics {
		if !ic.lib[g] {
			ic.complete[g], ic.lib[g] = true, true
		}
	}
}

// libGeneric reports whether g is one the built-ins declare.
func (c *Checker) libGeneric(g *types.GenericType) bool {
	return c.instCache.lib[g]
}

// reopen forgets g's instantiations: a declaration merging into g is about
// to change its body in place. It reports whether g was complete; the
// instances already handed out are kept for refillInstances.
func (ic *instantiationCache) reopen(g *types.GenericType) bool {
	if !ic.complete[g] {
		return false
	}
	delete(ic.complete, g)
	delete(ic.closed, g)
	for key, inst := range ic.inst {
		if key.generic == g {
			if obj, ok := inst.(*types.ObjectType); ok {
				ic.refilled[g] = append(ic.refilled[g], obj)
			}
			delete(ic.inst, key)
		}
	}
	return true
}

// markGenericComplete records that the generic declared as name (type and,
// for a class, constructor) has its final body.
func (c *Checker) markGenericComplete(name string) {
	if g, ok := c.lookupTypeNoPending(name).(*types.GenericType); ok {
		c.completeGeneric(g)
	}
	if v, _, ok := c.env.Resolve(name); ok {
		if g, isGeneric := v.(*types.GenericType); isGeneric {
			c.completeGeneric(g)
		}
	}
}

func (c *Checker) completeGeneric(g *types.GenericType) {
	if g.AwaitsBases() {
		return // see heritageResolved
	}
	c.instCache.complete[g] = true
	early := c.instCache.early[g]
	delete(c.instCache.early, g)
	body, ok := g.Body.(*types.ObjectType)
	if !ok {
		return
	}
	for _, e := range early {
		c.instCache.refilled[g] = append(c.instCache.refilled[g], e.obj)
	}
	if !c.genericClosed(g) {
		// Only a closed generic's instances stop the walks for type
		// parameters at their arguments; refilled, an open one's
		// `next(): Grow<Wrap<T>>` chain would lead those walks on forever.
		return
	}
	for _, e := range early {
		if e.obj.Instantiates != g || len(e.obj.GenericArgs) != len(g.TypeParameters) {
			continue
		}
		e.obj.ResetMembers()
		c.substituteMembersLazily(body, e.obj, e.substitution, map[types.Type]types.Type{body: e.obj})
		e.obj.ClosedInstance = true
	}
}

// refillInstances gives the instances of the complete generic g already made
// the members of g's body again, after a module augmentation merged members
// into the body in place (an instance's members are a substituted copy).
func (c *Checker) refillInstances(g *types.GenericType) {
	body, ok := g.Body.(*types.ObjectType)
	if !ok || !c.instCache.complete[g] {
		return
	}
	clear(c.thisViews)
	refill := func(obj *types.ObjectType) {
		if obj == nil || obj == body || obj.Instantiates != g || len(obj.GenericArgs) != len(g.TypeParameters) {
			return
		}
		substitution := make(map[string]types.Type, len(g.TypeParameters))
		for i, p := range g.TypeParameters {
			substitution[p.Name] = obj.GenericArgs[i]
		}
		if interfaceBody(g) != nil {
			substitution["this"] = obj
		}
		obj.ResetMembers()
		c.substituteMembersLazily(body, obj, substitution, map[types.Type]types.Type{body: obj})
	}
	for key, inst := range c.instCache.inst {
		if key.generic == g {
			obj, _ := inst.(*types.ObjectType)
			refill(obj)
		}
	}
	for _, obj := range c.instCache.refilled[g] {
		refill(obj)
	}
}

// objectMayMention is mayMentionTypeParamNames with a visited set reused
// across calls (substitution asks once per object it meets). When it reports
// no mention, seen holds every object the walk entered, none of which
// mentions names either; it is valid until the next call.
func (c *Checker) objectMayMention(t types.Type, names map[string]types.Type) (mentions bool, seen map[types.Type]bool) {
	// Reading a lazily substituted object's members mid-walk substitutes,
	// which asks again: a nested call takes a set of its own instead of
	// clearing the one this walk is using.
	seen, shadowed := c.mentionScratch, c.mentionShadowed
	c.mentionScratch, c.mentionShadowed = nil, nil
	if seen == nil {
		seen, shadowed = make(map[types.Type]bool), make(map[string]map[types.Type]bool)
	} else {
		clear(seen)
		clear(shadowed)
	}
	mentions = mayMentionTypeParamNames(t, names, seen, shadowed)
	c.mentionScratch, c.mentionShadowed = seen, shadowed
	return mentions, seen
}

// mayMentionTypeParamNames reports whether t can refer to a type parameter
// named in names. It is conservative: a kind of type it does not walk counts
// as a mention, so a false result means substitution leaves t unchanged. An
// object's display arguments (GenericArgs) count: instantiations are compared
// through them.
func mayMentionTypeParamNames(t types.Type, names map[string]types.Type, visited map[types.Type]bool, shadowed map[string]map[types.Type]bool) bool {
	return mayMentionTypeParamNamesAt(t, names, visited, shadowed, 0)
}

// maxMentionDepth bounds the walk: an infinitely expanding instantiation
// (interface L<T> { next: L<L<T>> }) yields a fresh lazy object at every
// level, which visited cannot catch. Past it the answer is "may mention".
const maxMentionDepth = 64

// typeWalkVisits counts the objects walks looking for type parameters enter: a
// test holds the work per declaration down with it (type_walk_test.go).
var typeWalkVisits atomic.Int64

func mayMentionTypeParamNamesAt(t types.Type, names map[string]types.Type, visited map[types.Type]bool, shadowed map[string]map[types.Type]bool, depth int) bool {
	if depth > maxMentionDepth {
		return true
	}
	if t == nil {
		return false
	}
	switch t.(type) {
	case *types.ConditionalType, *types.MappedType, *types.IndexedAccessType, *types.KeyofType, *types.TemplateLiteralType:
		// The walk ends at the first mention, so what it has been through
		// has none. Deferred types share their parts (both sides of
		// `T[keyof T]`, nested), and walking those anew each time is
		// exponential: vitest's config types never finished.
		if visited[t] {
			return false
		}
		visited[t] = true
	}
	switch tt := t.(type) {
	case *types.Primitive, *types.LiteralType:
		return false
	case *types.TypeParameterType:
		if tt.Parameter == nil {
			return true
		}
		_, ok := names[tt.Parameter.Name]
		return ok
	case *types.ArrayType:
		return mayMentionTypeParamNamesAt(tt.ElementType, names, visited, shadowed, depth+1)
	case *types.ReadonlyType:
		return mayMentionTypeParamNamesAt(tt.InnerType, names, visited, shadowed, depth+1)
	case *types.UnionType:
		for _, m := range tt.Types {
			if mayMentionTypeParamNamesAt(m, names, visited, shadowed, depth+1) {
				return true
			}
		}
		return false
	case *types.IntersectionType:
		for _, m := range tt.Types {
			if mayMentionTypeParamNamesAt(m, names, visited, shadowed, depth+1) {
				return true
			}
		}
		return false
	case *types.InstantiatedType:
		// Substitution changes `Promise<Page>` or a forward `BrowserType<X>`
		// only through its arguments. Counting them as mentions made every
		// object reaching one (all of playwright's) a copy per substitution.
		for _, a := range tt.TypeArguments {
			if mayMentionTypeParamNamesAt(a, names, visited, shadowed, depth+1) {
				return true
			}
		}
		return false
	case *types.GenericTypeAliasForwardReference:
		// A reference with an argument that did not resolve is kept as it
		// is by substitution. Counting it as a mention made every object
		// reaching fastify's FastifyInstance a copy per substitution, and
		// comparing the copies never finished.
		for _, a := range tt.TypeArguments {
			if a == nil {
				return false
			}
		}
		for _, a := range tt.TypeArguments {
			if mayMentionTypeParamNamesAt(a, names, visited, shadowed, depth+1) {
				return true
			}
		}
		return false
	case *types.InferType:
		// Declared by its conditional; substitution leaves it alone, unless
		// it is what the conditional inferred (substituteInferredTypes).
		_, inferred := names[inferKey(tt.TypeParameter)]
		return inferred
	case *types.ConditionalType:
		// Like tsc's couldContainTypeVariables. The true branch means the
		// conditional's own `infer T`, not an outer T: playwright's
		// Unboxed<Arg> (reachable from nearly every object) counted as
		// mentioning any T, so instantiating anything copied the graph.
		if mayMentionTypeParamNamesAt(tt.CheckType, names, visited, shadowed, depth+1) ||
			mayMentionTypeParamNamesAt(tt.ExtendsType, names, visited, shadowed, depth+1) ||
			mayMentionTypeParamNamesAt(tt.FalseType, names, visited, shadowed, depth+1) {
			return true
		}
		var inferred []*types.TypeParameter
		var inferNames []string
		collectInferTypeNames(tt.ExtendsType, &inferNames, map[types.Type]bool{})
		for _, n := range inferNames {
			inferred = append(inferred, &types.TypeParameter{Name: n})
		}
		trueNames, trueVisited := names, visited
		if unshadowed, shadows := unshadowedNames(names, inferred); shadows {
			trueNames, trueVisited = unshadowed, shadowedVisited(shadowed, unshadowed)
		}
		return mayMentionTypeParamNamesAt(tt.TrueType, trueNames, trueVisited, shadowed, depth+1)
	case *types.MappedType:
		// `[key in K]: V` binds its own key in V: hookable's nested mapped
		// types counted as mentioning every outer `key`, so expanding one
		// copied tsdown's whole hook graph per key.
		if mayMentionTypeParamNamesAt(tt.ConstraintType, names, visited, shadowed, depth+1) {
			return true
		}
		valueNames, valueVisited := names, visited
		if unshadowed, shadows := unshadowedNames(names, []*types.TypeParameter{{Name: tt.TypeParameter}}); shadows {
			valueNames, valueVisited = unshadowed, shadowedVisited(shadowed, unshadowed)
		}
		return mayMentionTypeParamNamesAt(tt.ValueType, valueNames, valueVisited, shadowed, depth+1) ||
			tt.NameType != nil && mayMentionTypeParamNamesAt(tt.NameType, valueNames, valueVisited, shadowed, depth+1)
	case *types.KeyofType:
		return mayMentionTypeParamNamesAt(tt.OperandType, names, visited, shadowed, depth+1)
	case *types.IndexedAccessType:
		return mayMentionTypeParamNamesAt(tt.ObjectType, names, visited, shadowed, depth+1) ||
			mayMentionTypeParamNamesAt(tt.IndexType, names, visited, shadowed, depth+1)
	case *types.TupleType:
		for _, e := range tt.ElementTypes {
			if mayMentionTypeParamNamesAt(e, names, visited, shadowed, depth+1) {
				return true
			}
		}
		for _, e := range tt.VariadicTypes() {
			if mayMentionTypeParamNamesAt(e, names, visited, shadowed, depth+1) {
				return true
			}
		}
		for _, e := range tt.Trailing {
			if mayMentionTypeParamNamesAt(e, names, visited, shadowed, depth+1) {
				return true
			}
		}
		return mayMentionTypeParamNamesAt(tt.RestElementType, names, visited, shadowed, depth+1)
	case *types.StringMappingType:
		return mayMentionTypeParamNamesAt(tt.Type, names, visited, shadowed, depth+1)
	case *types.TemplateLiteralType:
		for _, part := range tt.Parts {
			if !part.IsLiteral && mayMentionTypeParamNamesAt(part.Type, names, visited, shadowed, depth+1) {
				return true
			}
		}
		return false
	case *types.ObjectType:
		if visited[t] {
			return false
		}
		visited[t] = true
		typeWalkVisits.Add(1)
		if _, this := names["this"]; tt.OnlyArgumentsMention() || this && len(names) == 1 && tt.OwnsThis() {
			for _, a := range tt.GenericArgs {
				if mayMentionTypeParamNamesAt(a, names, visited, shadowed, depth+1) {
					return true
				}
			}
			return false
		}
		if source, subst, lazy := tt.LazySource(); lazy {
			// Its members will be source's with subst applied: a name can
			// come from source (unless subst replaces it) or from what subst
			// puts in. Reading them would fill them in, substituting and so
			// asking again, on and on through recursive generics.
			for _, v := range subst {
				if mayMentionTypeParamNamesAt(v, names, visited, shadowed, depth+1) {
					return true
				}
			}
			sourceNames, sourceVisited := names, visited
			for name := range subst {
				if _, ok := names[name]; ok {
					sourceNames = maps.Clone(names)
					for n := range subst {
						delete(sourceNames, n)
					}
					sourceVisited = shadowedVisited(shadowed, sourceNames)
					break
				}
			}
			return len(sourceNames) > 0 && mayMentionTypeParamNamesAt(source, sourceNames, sourceVisited, shadowed, depth+1)
		}
		if tt.ClassMeta != nil && tt.ClassMeta.IsClassInstance && !tt.Pending {
			// A class instance mentions outer parameters only through its
			// type arguments (its members name the class's own parameters,
			// already replaced by those arguments; a `this` in them is its
			// own): walking zod's class graph on every substitution never
			// finished.
			for _, a := range tt.GenericArgs {
				if mayMentionTypeParamNamesAt(a, names, visited, shadowed, depth+1) {
					return true
				}
			}
			return false
		}
		for _, p := range tt.Props() {
			if mayMentionTypeParamNamesAt(p, names, visited, shadowed, depth+1) {
				return true
			}
		}
		for _, a := range tt.GenericArgs {
			if mayMentionTypeParamNamesAt(a, names, visited, shadowed, depth+1) {
				return true
			}
		}
		for _, b := range tt.Bases() {
			if mayMentionTypeParamNamesAt(b, names, visited, shadowed, depth+1) {
				return true
			}
		}
		for _, sigs := range [][]*types.Signature{tt.CallSigs(), tt.ConstructSigs()} {
			for _, sig := range sigs {
				if sig == nil {
					continue
				}
				sigNames, sigVisited := names, visited
				if unshadowed, shadows := unshadowedNames(names, sig.TypeParameters); shadows {
					// `waitForEvent<T>(...)` means its own T: an outer T
					// doesn't reach it.
					sigNames, sigVisited = unshadowed, shadowedVisited(shadowed, unshadowed)
				}
				for _, p := range sig.ParameterTypes {
					if mayMentionTypeParamNamesAt(p, sigNames, sigVisited, shadowed, depth+1) {
						return true
					}
				}
				if mayMentionTypeParamNamesAt(sig.ReturnType, sigNames, sigVisited, shadowed, depth+1) ||
					mayMentionTypeParamNamesAt(sig.RestParameterType, sigNames, sigVisited, shadowed, depth+1) ||
					mayMentionTypeParamNamesAt(sig.ThisType, sigNames, sigVisited, shadowed, depth+1) {
					return true
				}
				// Not the signature's own type parameters' constraints and
				// defaults deeper down: substitution keeps them, so counting
				// them made every object reaching an instantiated
				// ElementHandle<T> (`evaluate<R, Arg, O extends T = T>`)
				// mention T forever. The method being substituted itself
				// (`on<K extends keyof T & string>(name: K): K`) mentions T
				// there: its copy carries the outer substitution its
				// constraint and default are read through.
				if depth == 0 && len(sig.TypeParameters) > 0 {
					for _, tp := range sig.TypeParameters {
						if tp != nil && (mayMentionTypeParamNamesAt(tp.Constraint, sigNames, sigVisited, shadowed, depth+1) ||
							mayMentionTypeParamNamesAt(tp.Default, sigNames, sigVisited, shadowed, depth+1)) {
							return true
						}
					}
				}
			}
		}
		for _, sig := range tt.IndexSigs() {
			if sig != nil && (mayMentionTypeParamNamesAt(sig.KeyType, names, visited, shadowed, depth+1) || mayMentionTypeParamNamesAt(sig.ValueType, names, visited, shadowed, depth+1) || mayMentionTypeParamNamesAt(sig.ConstraintType, names, visited, shadowed, depth+1)) {
				return true
			}
		}
		return false
	case *types.ParameterizedForwardReferenceType:
		for _, a := range tt.TypeArguments {
			if mayMentionTypeParamNamesAt(a, names, visited, shadowed, depth+1) {
				return true
			}
		}
		return false
	case *types.TypePredicateType:
		return mayMentionTypeParamNamesAt(tt.Type, names, visited, shadowed, depth+1)
	}
	// substituteTypesWithVisited returns every other kind as it is (a
	// generic's declaration, typeof, an enum, a plain forward reference).
	return false
}

// shadowedVisited is the visited set of a walk for the names still in scope
// under a shadowing declaration. What is settled for fewer names isn't for
// all of them, so each set of names gets its own, shared by every place it
// is reached from: a fresh one per generic method or conditional re-walked
// playwright's graph from each of them.
func shadowedVisited(shadowed map[string]map[types.Type]bool, names map[string]types.Type) map[types.Type]bool {
	keys := make([]string, 0, len(names))
	for name := range names {
		keys = append(keys, name)
	}
	sort.Strings(keys)
	key := strings.Join(keys, ",")
	set := shadowed[key]
	if set == nil {
		set = make(map[types.Type]bool)
		shadowed[key] = set
	}
	return set
}

// unshadowedNames drops from names the type parameters a generic signature
// declares itself, reporting whether it declared any of them.
// mappedKeyCaptures reports whether substituting into the value of a mapped
// type with key name would put a type that mentions a parameter called name
// where the value mentions another substituted parameter.
func mappedKeyCaptures(substitution map[string]types.Type, name string, value types.Type) bool {
	key := map[string]types.Type{name: nil}
	for param, t := range substitution {
		if param == name || t == nil {
			continue
		}
		// The value is usually small (`T[P]`) and t may be a whole library
		// graph, so the value is asked first.
		if !typeMayMentionName(value, param, map[string]types.Type{param: nil}) {
			continue
		}
		if typeMayMentionName(t, name, key) {
			return true
		}
	}
	return false
}

// mentionCache memoizes typeMayMentionName: the substituted types are often
// whole library graphs (zod's schema types), walked again for every mapped
// type instantiated with them.
var mentionCache sync.Map // mentionKey -> bool

type mentionKey struct {
	t    types.Type
	name string
}

// typeMayMentionName reports whether t may mention a type parameter called
// name (key is {name: nil}).
func typeMayMentionName(t types.Type, name string, key map[string]types.Type) bool {
	k := mentionKey{t, name}
	if v, ok := mentionCache.Load(k); ok {
		return v.(bool)
	}
	r := mayMentionTypeParamNames(t, key, map[types.Type]bool{}, map[string]map[types.Type]bool{})
	mentionCache.Store(k, r)
	return r
}

func unshadowedNames[V any](names map[string]V, own []*types.TypeParameter) (map[string]V, bool) {
	var out map[string]V
	for _, tp := range own {
		if tp == nil {
			continue
		}
		if _, ok := names[tp.Name]; !ok {
			continue
		}
		if out == nil {
			out = maps.Clone(names)
		}
		delete(out, tp.Name)
	}
	return out, out != nil
}

// substituteMembersLazily makes result's members typ's, substituted when
// first read.
func (c *Checker) substituteMembersLazily(typ, result *types.ObjectType, substitution map[string]types.Type, visited map[types.Type]types.Type) {
	// The caller may reuse its map for another substitution.
	subst, env := maps.Clone(substitution), c.env
	result.SetLazyMembers(typ, subst, func(ot *types.ObjectType) {
		// Substitute as where the instantiation was written (`typeof x`
		// resolves in that scope); what it reports was reported there.
		saved := c.env
		c.env = env
		c.noteFilled(typ, ot, subst, env)
		c.speculate(func() { c.substituteMembers(typ, ot, subst, visited) })
		c.env = saved
	})
}

// substituteMembers fills in result's members: typ's, substituted.
func (c *Checker) substituteMembers(typ, result *types.ObjectType, substitution map[string]types.Type, visited map[types.Type]types.Type) {
	sub := func(t types.Type) types.Type { return c.substituteTypesWithVisited(t, substitution, visited) }
	result.Properties = make(map[string]types.Type, len(typ.Props()))
	result.OptionalProperties = make(map[string]bool, len(typ.OptionalProps()))
	result.ReadOnlyProperties = make(map[string]bool, len(typ.ReadOnlyProps()))
	result.StringKeys = typ.StringKeyNames()
	for propName, isOptional := range typ.OptionalProps() {
		result.OptionalProperties[propName] = isOptional
	}
	for propName, isReadOnly := range typ.ReadOnlyProps() {
		result.ReadOnlyProperties[propName] = isReadOnly
	}
	defer c.lateMembers(typ, result, sub)()
	// Inherited members come from the bases: ZodObject<..., Output>
	// reads _output through `extends ZodType<Output, ...>`.
	if bases := typ.Bases(); len(bases) > 0 {
		result.BaseTypes = make([]types.Type, len(bases))
		for i, base := range bases {
			result.BaseTypes[i] = sub(base)
		}
	}
	// A type operator over `this` (`keyof this`) is evaluated from result's own
	// members, so once they are there.
	var overThis []string
	bindsThis := typ.This != nil && substitution["this"] == types.Type(result)
	for _, propName := range typ.PropertyNames() {
		prop := typ.Props()[propName]
		if bindsThis && typ.PropertyMentionsThis(propName) && isTypeOperator(prop) {
			overThis = append(overThis, propName)
			result.SetProperty(propName, types.Any)
			continue
		}
		if late, ok := result.Properties[propName].(*types.LateType); ok {
			result.SetProperty(propName, types.Unwrap(late))
			continue
		}
		result.SetProperty(propName, sub(prop))
	}
	for _, propName := range overThis {
		result.SetProperty(propName, c.substituteTypes(typ.Props()[propName], substitution))
	}
	typ.CopyWriteTypes(result, sub)
	if sigs := typ.IndexSigs(); sigs != nil {
		index := make([]*types.IndexSignature, len(sigs))
		for i, sig := range sigs {
			index[i] = &types.IndexSignature{
				ParamName:      sig.ParamName,
				KeyType:        sub(sig.KeyType),
				ValueType:      sub(sig.ValueType),
				IsMapped:       sig.IsMapped,
				TypeParameter:  sig.TypeParameter,
				ConstraintType: sub(sig.ConstraintType),
				MentionsThis:   sig.MentionsThis,
				Synthetic:      sig.Synthetic,
				SymbolName:     sig.SymbolName,
			}
		}
		result.IndexSignatures = index
	}
	// Signature slices are assigned once complete: a recursive visit of
	// result meanwhile (it is in visited) must not see empty slots.
	if sigs := typ.CallSigs(); sigs != nil {
		result.CallSignatures = c.substituteSignatures(sigs, substitution, visited)
	}
	if sigs := typ.ConstructSigs(); sigs != nil {
		result.ConstructSignatures = c.substituteSignatures(sigs, substitution, visited)
	}
}

func (c *Checker) substituteSignatures(sigs []*types.Signature, substitution map[string]types.Type, visited map[types.Type]types.Type) []*types.Signature {
	out := make([]*types.Signature, len(sigs))
	for i, sig := range sigs {
		sigSubstitution, sigVisited := substitution, visited
		if unshadowed, shadows := unshadowedNames(substitution, sig.TypeParameters); shadows {
			if len(unshadowed) == 0 {
				out[i] = sig
				continue
			}
			// The memo belongs to the full substitution.
			sigSubstitution, sigVisited = unshadowed, make(map[types.Type]types.Type)
		}
		sub := func(t types.Type) types.Type { return c.substituteTypesWithVisited(t, sigSubstitution, sigVisited) }
		// A method's own type parameters constrained by the outer ones
		// (`create<TOptions extends RuntimeConfigOptions<TContext, TMeta>>`
		// of a TRPCBuilder<object, object>), or defaulting to them (Promise's
		// `then<TResult1 = T>`), keep their identity; the call substitutes
		// their constraints and defaults (constraintOf, defaultOf).
		outer := sig.OuterSubstitution
		if readsOuterParameters(sig) {
			outer = c.mergeOuterSubstitution(sig.OuterSubstitution, sigSubstitution)
		}
		params := make([]types.Type, len(sig.ParameterTypes))
		for j, p := range sig.ParameterTypes {
			params[j] = sub(p)
		}
		out[i] = &types.Signature{
			TypeParameters:    sig.TypeParameters,
			OuterSubstitution: outer,
			ParameterNames:    sig.ParameterNames,
			ParameterTypes:    params,
			ReturnType:        sub(sig.ReturnType),
			OptionalParams:    sig.OptionalParams,
			IsVariadic:        sig.IsVariadic,
			StrictVariance:    sig.StrictVariance,
			ParamOfTypeParam:  sig.NoteReplacedParams(params),
			IsMethodDecl:      sig.IsMethodDecl,
			RestParameterType: sub(sig.RestParameterType),
			ThisType:          sub(sig.ThisType),
			MentionsThis:      sig.MentionsThis,
		}
	}
	return out
}

// mergeOuterSubstitution is the outer substitution earlier followed by a
// later one: what earlier replaced a parameter by is substituted too (an
// interface inherits `this` as its own `this`, bound later).
func (c *Checker) mergeOuterSubstitution(earlier, later map[string]types.Type) map[string]types.Type {
	if len(earlier) == 0 {
		return later
	}
	merged := make(map[string]types.Type, len(earlier)+len(later))
	visited := make(map[types.Type]types.Type)
	for name, t := range earlier {
		merged[name] = c.substituteTypesWithVisited(t, later, visited)
	}
	for name, t := range later {
		if _, ok := merged[name]; !ok {
			merged[name] = t
		}
	}
	return merged
}

// checkIndexedAccessKeyExists reports TS2339 for `T['nope']` where T is an
// object type without that property. An interface indexing itself
// (`backdropBlur: ThemeConfig['blur']`) is still being declared here, so the
// check runs once all declarations are done.
func (c *Checker) checkIndexedAccessKeyExists(indexNode parser.Node, objectType, indexType types.Type) {
	lit, ok := indexType.(*types.LiteralType)
	if !ok || lit.Value.Type() != vm.TypeString {
		return
	}
	if _, ok := objectType.(*types.ObjectType); !ok {
		return
	}
	key := lit.Value.AsString()
	c.deferRelationCheck(func() {
		obj, ok := c.settleType(objectType).(*types.ObjectType)
		if !ok || obj.Incomplete() || c.hasOpaqueBase(obj, 0) {
			return
		}
		if _, exists := obj.EffectiveProperty(key); exists {
			return
		}
		for _, sig := range obj.IndexSigs() {
			if sig.KeyType == types.String {
				return
			}
		}
		c.addErrorWithCode(indexNode, errors.TS2339, fmt.Sprintf("Property '%s' does not exist on type '%s'.", key, obj.String()))
	})
}

// hasOpaqueBase reports whether obj extends something whose members are not
// known here: @types/node's `interface Response extends _Response {}`, where
// _Response is a conditional type on globalThis. A key missing from what is
// known may come from it.
func (c *Checker) hasOpaqueBase(obj *types.ObjectType, depth int) bool {
	if depth > 16 {
		return true
	}
	for _, base := range obj.Bases() {
		b := c.settleType(base)
		if inst, ok := b.(*types.InstantiatedType); ok {
			b = inst.Substitute()
		}
		baseObj, ok := b.(*types.ObjectType)
		if !ok || baseObj.Incomplete() {
			return true
		}
		if baseObj != obj && c.hasOpaqueBase(baseObj, depth+1) {
			return true
		}
	}
	return false
}

// isConcreteNonArrayType reports whether t is a primitive, a literal or a
// plain object type, none of which can be an array.
func isConcreteNonArrayType(t types.Type) bool {
	switch tt := t.(type) {
	case *types.Primitive, *types.LiteralType:
		return t != types.Any && t != types.Never && t != types.Unknown
	case *types.ObjectType:
		return !tt.IsCallable() && len(tt.IndexSigs()) == 0 && tt.Props()["length"] == nil
	}
	return false
}
