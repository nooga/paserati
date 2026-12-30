package checker

import (
	"fmt"

	"github.com/nooga/paserati/pkg/errors"
	"github.com/nooga/paserati/pkg/lexer"
	"github.com/nooga/paserati/pkg/parser"
	"github.com/nooga/paserati/pkg/types"
)

// --- NEW: Type Alias Statement Check ---

// resolvePendingAlias resolves a top-level alias that Pass 1 has not reached
// yet, because a reference to it was met first. It reports whether name was
// such an alias.
func (c *Checker) resolvePendingAlias(name string) bool {
	node, ok := c.pendingAliases[name]
	if !ok || c.resolvingTypeAliases[name] {
		return false
	}
	outerEnv := c.env
	c.env = c.pendingAliasEnv
	defer func() { c.env = outerEnv }()
	c.checkTypeAliasStatement(node)
	return true
}

// deferredTypeofMember is an interface member typed `typeof f` that Pass 1
// met before Pass 2 hoisted f's declaration.
type deferredTypeofMember struct {
	obj   *types.ObjectType
	name  string
	query *types.TypeofType
	// settled is what the member was last set to.
	settled types.Type
}

// resolveDeferredTypeofMembers settles, in place, the members whose `typeof`
// names a declaration hoisted since (`waitFor: typeof waitFor` before
// `declare function waitFor`). It runs after Pass 2, so bodies see them, and
// again after Pass 3 (final), when f's inferred return type is known.
func (c *Checker) resolveDeferredTypeofMembers(final bool) {
	for i := range c.deferredTypeofMembers {
		m := &c.deferredTypeofMembers[i]
		if cur := m.obj.Props()[m.name]; cur != m.query && (m.settled == nil || cur != m.settled) {
			continue
		}
		resolved := c.resolveTypeofTypeIfNeeded(m.query)
		if _, still := resolved.(*types.TypeofType); still || resolved == nil || resolved == types.Any {
			continue
		}
		m.obj.SetProperty(m.name, resolved)
		m.settled = resolved
	}
	if final {
		c.deferredTypeofMembers = nil
	}
}

func (c *Checker) checkTypeAliasStatement(node *parser.TypeAliasStatement) {
	// Called ONLY during Pass 1 for hoisted aliases.
	if c.pendingAliases != nil && node.Name != nil && c.pendingAliases[node.Name.Value] == node {
		delete(c.pendingAliases, node.Name.Value)
	} else if c.pendingAliases != nil && node.Name != nil && c.env == c.pendingAliasEnv {
		if _, stillPending := c.pendingAliases[node.Name.Value]; !stillPending {
			// Already resolved on demand by an earlier reference.
			if t, exists := c.env.ResolveTypeLocal(node.Name.Value); exists {
				if _, fwd := t.(*types.TypeAliasForwardReference); !fwd {
					return
				}
			}
		}
	}

	// 1. Check if already defined (belt-and-suspenders check)
	// Note: We use c.env which IS the globalEnv during Pass 1
	// If the type exists but is a forward reference placeholder from Pass 0, we should continue
	// to resolve the actual type
	if existingType, exists := c.env.ResolveTypeLocal(node.Name.Value); exists {
		if _, isForwardRef := existingType.(*types.TypeAliasForwardReference); !isForwardRef {
			debugPrintf("// [Checker TypeAlias P1] Alias '%s' already defined? Skipping.\n", node.Name.Value)
			return // Should not happen if parser prevents duplicates
		}
		debugPrintf("// [Checker TypeAlias P1] Alias '%s' has forward reference, resolving now.\n", node.Name.Value)
	}

	// 2. Handle generic type aliases
	if len(node.TypeParameters) > 0 {
		c.checkGenericTypeAliasStatement(node)
		return
	}

	// 3. Mark this type alias as being resolved to prevent infinite recursion
	c.resolvingTypeAliases[node.Name.Value] = true
	defer func() {
		delete(c.resolvingTypeAliases, node.Name.Value)
	}()

	// 4. Resolve the RHS type using the CURRENT (global) environment
	// This allows aliases to reference previously defined aliases in the same pass
	aliasedType := c.resolveTypeAnnotation(node.Type) // Uses c.env (globalEnv)
	if aliasedType == nil {
		debugPrintf("// [Checker TypeAlias P1] Failed to resolve type for alias '%s'. Defining as Any.\n", node.Name.Value)
		if !c.env.DefineTypeAlias(node.Name.Value, types.Any) {
			debugPrintf("// [Checker TypeAlias P1] WARNING: DefineTypeAlias failed for '%s' (as Any).\n", node.Name.Value)
		}
		return
	}

	// A union, intersection, mapped or conditional type written as the
	// alias's type prints as the alias (tsc's aliasSymbol).
	if len(node.TypeParameters) == 0 && aliasNamesWrittenType(node.Type, aliasedType) {
		types.SetTypeAlias(aliasedType, &types.AliasRef{Name: node.Name.Value})
	}

	// An alias of an object type literal names that type: it prints as the
	// alias, as tsc does.
	if _, isLiteral := node.Type.(*parser.ObjectTypeExpression); isLiteral {
		if obj, ok := aliasedType.(*types.ObjectType); ok && obj.DisplayName == "" && obj.GenericName == "" && !obj.IsInterface && obj.ClassMeta == nil {
			obj.DisplayName = node.Name.Value
		}
	}

	// 5. Define the alias in the CURRENT (global) environment
	if !c.env.DefineTypeAlias(node.Name.Value, aliasedType) {
		debugPrintf("// [Checker TypeAlias P1] WARNING: DefineTypeAlias failed for '%s'.\n", node.Name.Value)
	} else {
		if checkerDebug {
			debugPrintf("// [Checker TypeAlias P1] Defined alias '%s' as type '%s' in env %p\n", node.Name.Value, aliasedType.String(), c.env)
		}
	}
	// No need to set computed type on the TypeAliasStatement node itself
}

// checkGenericTypeAliasStatement handles generic type alias declarations
func (c *Checker) checkGenericTypeAliasStatement(node *parser.TypeAliasStatement) {
	defer c.markGenericComplete(node.Name.Value)
	if checkerDebug {
		debugPrintf("// [Checker TypeAlias P1] Processing generic type alias '%s' with %d type parameters\n",
			node.Name.Value, len(node.TypeParameters))
	}

	// Mark this type alias as being resolved to prevent infinite recursion
	c.resolvingTypeAliases[node.Name.Value] = true
	defer func() {
		delete(c.resolvingTypeAliases, node.Name.Value)
	}()

	// 1. Create the type parameters, then resolve constraints and defaults with
	// every parameter in scope (`<A, B extends keyof A>`).
	typeParams := make([]*types.TypeParameter, len(node.TypeParameters))
	for i, param := range node.TypeParameters {
		typeParams[i] = &types.TypeParameter{
			Name: param.Name.Value,
		}
	}

	// Create a new environment with type parameters available as TypeParameterType
	genericEnv := NewEnclosedEnvironment(c.env)
	for _, typeParam := range typeParams {
		paramType := &types.TypeParameterType{
			Parameter: typeParam,
		}
		genericEnv.DefineTypeAlias(typeParam.Name, paramType)
	}

	outerEnv := c.env
	c.env = genericEnv
	for i, param := range node.TypeParameters {
		typeParam := typeParams[i]

		// Handle constraint if present
		if param.Constraint != nil {
			constraintType := c.resolveTypeAnnotation(param.Constraint)
			if constraintType != nil {
				typeParam.SetConstraint(constraintType)
			}
		}

		// Handle default type if present
		if param.DefaultType != nil {
			defaultType := c.resolveTypeAnnotation(param.DefaultType)
			if defaultType != nil {
				typeParam.Default = defaultType

				// Validate that default type satisfies constraint if both are present
				if typeParam.Constraint != nil {
					constraint, node := typeParam.Constraint, param.DefaultType
					check := func() {
						if !c.satisfiesTypeArgConstraint(defaultType, constraint)() {
							c.addError(node, fmt.Sprintf("default type '%s' does not satisfy constraint '%s'", defaultType.String(), constraint.String()))
						}
					}
					if c.awaitsUndeclaredAlias(defaultType) {
						c.deferRelationCheck(check)
					} else {
						check()
					}
				}
			}
		}
	}
	c.env = outerEnv

	// 2. Create the body type with TypeParameterType references
	// Save current environment and switch to generic environment
	savedEnv := c.env
	c.env = genericEnv

	// Resolve the RHS type with TypeParameterType references
	bodyType := c.resolveTypeAnnotation(node.Type)
	if bodyType == nil {
		debugPrintf("// [Checker TypeAlias P1] Failed to resolve body type for generic alias '%s'. Using Any.\n", node.Name.Value)
		bodyType = types.Any
	}

	// Restore environment
	c.env = savedEnv

	if _, isLiteral := node.Type.(*parser.ObjectTypeExpression); isLiteral {
		if obj, ok := bodyType.(*types.ObjectType); ok && obj.DisplayName == "" && !obj.IsInterface && obj.ClassMeta == nil {
			nameGenericType(obj, node.Name.Value, typeParams)
		}
	}

	// 3. Create the GenericType
	genericType := &types.GenericType{
		Name:           node.Name.Value,
		TypeParameters: typeParams,
		Body:           bodyType,
	}

	// 4. Define in environment
	if !c.env.DefineTypeAlias(node.Name.Value, genericType) {
		debugPrintf("// [Checker TypeAlias P1] WARNING: DefineTypeAlias failed for generic type alias '%s'.\n", node.Name.Value)
	} else {
		if checkerDebug {
			debugPrintf("// [Checker TypeAlias P1] Defined generic type alias '%s' with %d type parameters in env %p\n",
				node.Name.Value, len(typeParams), c.env)
		}
	}
}

// --- NEW: Interface Declaration Check ---

func (c *Checker) resolveExtendedInterfaceObjectType(t types.Type) (*types.ObjectType, bool) {
	t = types.GetEffectiveType(t)

	if objType, ok := t.(*types.ObjectType); ok {
		return objType, true
	}

	if instType, ok := t.(*types.InstantiatedType); ok {
		substituted := types.GetEffectiveType(instType.Substitute())
		if objType, ok := substituted.(*types.ObjectType); ok {
			return objType, true
		}
	}

	// An interface may extend any object type: an intersection of object types
	// contributes the members of all its parts; arrays, tuples and mapped types
	// are accepted (their members are not modelled as properties here).
	switch tt := t.(type) {
	case *types.IntersectionType:
		merged := types.NewObjectType()
		for _, part := range tt.Types {
			obj, ok := c.resolveExtendedInterfaceObjectType(part)
			if !ok {
				return nil, false
			}
			for _, name := range obj.PropertyNames() {
				prop := obj.Props()[name]
				merged.SetProperty(name, prop)
				if obj.OptionalProps() != nil && obj.OptionalProps()[name] {
					merged.OptionalProps()[name] = true
				}
			}
			merged.Materialize()
			merged.CallSignatures = append(merged.CallSigs(), obj.CallSigs()...)
			merged.Materialize()
			merged.ConstructSignatures = append(merged.ConstructSigs(), obj.ConstructSigs()...)
		}
		return merged, true
	case *types.MappedType:
		// `interface TRPCContextState<T> extends Required<TRPCContextProps<T>>`:
		// the keys are known even while T is generic.
		if obj, ok := c.expandIfMappedType(tt).(*types.ObjectType); ok {
			return obj, true
		}
		return types.NewObjectType(), true
	case *types.ArrayType:
		return c.arrayMembersObject(tt.ElementType, false), true
	case *types.TupleType:
		return types.NewObjectType(), true
	case *types.ReadonlyType:
		if arr, ok := tt.InnerType.(*types.ArrayType); ok {
			return c.arrayMembersObject(arr.ElementType, true), true
		}
		return c.resolveExtendedInterfaceObjectType(tt.InnerType)
	}

	return nil, false
}

func (c *Checker) checkInterfaceDeclaration(node *parser.InterfaceDeclaration) {
	// Called during Pass 1 for interface declarations
	c.checkImplicitAnyInterfaceMembers(node.Properties)

	// Check that interface name is not a primitive type name (TS2427)
	switch node.Name.Value {
	case "string", "number", "boolean", "symbol", "bigint", "object":
		c.addErrorWithCode(node.Name, errors.TS2427, fmt.Sprintf("Interface name cannot be '%s'.", node.Name.Value))
	}

	// 1. Handle generic interfaces, and a declaration without type
	// parameters merging into a generic one whose parameters all have
	// defaults (@types/node's `interface Buffer` beside
	// `interface Buffer<TArrayBuffer extends ArrayBufferLike = ArrayBufferLike>`).
	if len(node.TypeParameters) > 0 {
		c.checkGenericInterfaceDeclaration(node)
		return
	}
	if existing, ok := c.env.ResolveTypeLocal(node.Name.Value); ok {
		if g, ok := existing.(*types.GenericType); ok && minTypeArgumentCount(g.TypeParameters) == 0 {
			c.checkGenericInterfaceDeclaration(node)
			return
		}
	}

	// 2. Get or create the interface ObjectType. Multiple interface declarations with the
	// same name are merged (TypeScript declaration merging). Each new declaration adds its
	// members to the same ObjectType.
	var interfaceType *types.ObjectType
	if existingType, exists := c.env.ResolveTypeLocal(node.Name.Value); exists {
		if objType, ok := existingType.(*types.ObjectType); ok {
			// Merge into the existing interface type (declaration merging).
			interfaceType = objType
			debugPrintf("// [Checker Interface P1] Merging into existing interface '%s'\n", node.Name.Value)
		}
		// If it's not an ObjectType (e.g., a class type alias), fall through to create new.
	}
	if interfaceType == nil {
		if builtin := c.builtinInterface(node.Name.Value); builtin != nil {
			interfaceType = builtin
			c.env.setTypeAlias(node.Name.Value, builtin)
		}
	}
	if interfaceType == nil {
		interfaceType = &types.ObjectType{
			Properties:         make(map[string]types.Type),
			OptionalProperties: make(map[string]bool),
			IsInterface:        true,
			DisplayName:        node.Name.Value,
		}
		if !c.env.DefineTypeAlias(node.Name.Value, interfaceType) {
			debugPrintf("// [Checker Interface P1] WARNING: DefineTypeAlias failed for interface '%s'.\n", node.Name.Value)
		}
		debugPrintf("// [Checker Interface P1] Registered interface '%s'\n", node.Name.Value)
	}

	if node.Doc != "" {
		interfaceType.Doc = node.Doc
	}
	// Complete once this declaration's members and bases are in.
	defer func() { interfaceType.Pending = false }()
	if interfaceType.DisplayName == "" && interfaceType.GenericName == "" && interfaceType.ClassMeta == nil {
		interfaceType.DisplayName = node.Name.Value // a placeholder made before the declaration was reached
		interfaceType.IsInterface = true
	}

	// Use the interface type's properties maps (either from placeholder or new)
	properties := interfaceType.Props()
	// inherited holds the members this declaration only inherits so far.
	inherited := map[string]bool{}
	optionalProperties := interfaceType.OptionalProps()
	if optionalProperties == nil {
		optionalProperties = make(map[string]bool)
		interfaceType.Materialize()
		interfaceType.OptionalProperties = optionalProperties
	}
	var indexSignatures []*types.IndexSignature
	var callSignatures []*types.Signature
	var extendedObjs []*types.ObjectType
	previousIndexSignatures := interfaceType.IndexSigs()

	outerThisType := c.currentThisType
	c.currentThisType = interfaceType
	defer func() { c.currentThisType = outerThisType }()

	// First, inherit properties from extended interfaces
	for baseIndex, extendedInterfaceExpr := range node.Extends {
		// Resolve the extended interface type expression (supports both simple names and generic applications)
		if id, ok := extendedInterfaceExpr.(*parser.Identifier); ok && primitiveBaseTypeNames[id.Value] {
			c.reportInvalidInterfaceBase(extendedInterfaceExpr, nil)
			continue
		}
		if c.deferUndeclaredBase(node, baseIndex, interfaceType, nil) {
			continue
		}
		errorsBefore := len(c.errors)
		extendedType := c.resolveTypeAnnotation(extendedInterfaceExpr)
		if extendedType == nil {
			if len(c.errors) == errorsBefore {
				c.addError(extendedInterfaceExpr, "failed to resolve extended interface type")
			}
			continue
		}

		// The extended type should resolve to an ObjectType. Instantiated object
		// types such as Promise<string> are valid interface bases in TypeScript.
		if id, ok := extendedInterfaceExpr.(*parser.Identifier); ok && extendedType == types.Any &&
			c.globalScope != nil && c.globalScope.typeAliases[id.Value] == types.Any {
			// A lib global no file has declared yet: inherit its members
			// once one does.
			c.recordLateBase(interfaceType, id.Value)
		}
		if extendedObjectType, ok := c.resolveExtendedInterfaceObjectType(extendedType); ok {
			extendedObjs = append(extendedObjs, extendedObjectType)
			c.recordDerived(extendedObjectType, interfaceType)
			// Copy all properties from the extended interface
			rb := newThisRebind(extendedObjectType, interfaceType)
			forEachEffectiveMember(extendedObjectType, func(owner *types.ObjectType, propName string) {
				if _, own := properties[propName]; own && !inherited[propName] {
					// Declared by an earlier declaration (or the class
					// merged in): a base member does not replace it.
					return
				}
				inherited[propName] = true
				propType := owner.Props()[propName]
				interfaceType.SetProperty(propName, c.rebindThisType(propType, rb))
				interfaceType.SetPropertyDoc(propName, owner.PropertyDoc(propName))
				setReadonlyProperty(interfaceType, propName, owner.ReadOnlyProps()[propName])
				// Copy optional property flags
				if owner.OptionalProps() != nil && owner.OptionalProps()[propName] {
					optionalProperties[propName] = true
				}
			})
			c.keepClassBaseForAccess(interfaceType, extendedObjectType)
			if checkerDebug {
				debugPrintf("// [Checker Interface P1] Interface '%s' inherited %d properties from extended interface\n",
					node.Name.Value, len(extendedObjectType.Props()))
			}
		} else if _, ok := extendedType.(*types.GenericTypeAliasForwardReference); ok {
			// Allow inheritance from generic forward references (unresolved type-only imports)
			// We can't copy properties since we don't know the structure, but we allow the syntax
			if checkerDebug {
				debugPrintf("// [Checker Interface P1] Interface '%s' extends unresolved generic type '%s', allowing for type-only imports\n",
					node.Name.Value, extendedType.String())
			}
		} else if baseObjects, valid := c.interfaceBaseObjects(extendedType); valid {
			// Arrays, tuples, `any` (e.g. Function) and intersections of object
			// types are valid bases; inherit whatever object members they have.
			for _, baseObject := range baseObjects {
				c.recordDerived(baseObject, interfaceType)
				rb := newThisRebind(baseObject, interfaceType)
				forEachEffectiveMember(baseObject, func(owner *types.ObjectType, propName string) {
					if _, own := properties[propName]; own && !inherited[propName] {
						return
					}
					inherited[propName] = true
					propType := owner.Props()[propName]
					interfaceType.SetProperty(propName, c.rebindThisType(propType, rb))
					interfaceType.SetPropertyDoc(propName, owner.PropertyDoc(propName))
					setReadonlyProperty(interfaceType, propName, owner.ReadOnlyProps()[propName])
					if owner.OptionalProps() != nil && owner.OptionalProps()[propName] {
						optionalProperties[propName] = true
					}
				})
			}
		} else {
			c.reportInvalidInterfaceBase(extendedInterfaceExpr, extendedType)
		}
	}

	// Then, add/override properties from this interface's declaration
	for _, prop := range node.Properties {
		if prop.IsIndexSignature {
			// Handle index signature: [key: KeyType]: ValueType
			keyType := c.resolveTypeAnnotation(prop.KeyType)
			if keyType == nil {
				debugPrintf("// [Checker Interface P1] Failed to resolve key type for index signature in interface '%s'. Using string.\n", node.Name.Value)
				keyType = types.String
			}

			valueType := c.resolveTypeAnnotation(prop.ValueType)
			if valueType == nil {
				debugPrintf("// [Checker Interface P1] Failed to resolve value type for index signature in interface '%s'. Using Any.\n", node.Name.Value)
				valueType = types.Any
			}

			indexSignature := &types.IndexSignature{
				KeyType:   keyType,
				ValueType: valueType,
				Readonly:  prop.Readonly,
				ParamName: identName(prop.KeyName),
			}
			c.reportDuplicateIndexSignature(prop.KeyName, indexSignatures, indexSignature)
			indexSignatures = append(indexSignatures, indexSignature)

			if checkerDebug {
				debugPrintf("// [Checker Interface P1] Interface '%s' has index signature [%s]: %s\n",
					node.Name.Value, keyType.String(), valueType.String())
			}
		} else if prop.IsConstructorSignature {
			// For constructor signatures, add them as a special "new" property
			// This allows the interface to describe both instance properties and constructor behavior
			constructorType := c.resolveTypeAnnotation(prop.Type)
			if constructorType == nil {
				debugPrintf("// [Checker Interface P1] Failed to resolve constructor type in interface '%s'. Using Any.\n", node.Name.Value)
				constructorType = types.Any
			}
			if sigs := c.extractConstructSignaturesFromType(constructorType); len(sigs) > 0 {
				// A construct signature is a member of the interface type, not a property.
				interfaceType.Materialize()
				interfaceType.ConstructSignatures = append(interfaceType.ConstructSigs(), sigs...)
			} else {
				interfaceType.SetProperty("new", constructorType)
			}
			// Constructor signatures are always required (not optional)
		} else if prop.IsComputedProperty {
			// This is a computed property: [expr]: Type
			if prop.ComputedName != nil {
				c.deferredComputedKeyChecks = append(c.deferredComputedKeyChecks, deferredComputedKeyCheck{expr: prop.ComputedName, env: c.env, typeOnlyOK: true, typeContext: true})
				if isNonBindableDynamicName(prop.ComputedName) {
					c.addErrorAtStart(prop.ComputedName, errors.TS1169, "A computed property name in an interface must refer to an expression whose type is a literal type or a 'unique symbol' type.")
				}
			}
			propType := c.resolveTypeAnnotation(prop.Type)
			if propType == nil {
				debugPrintf("// [Checker Interface P1] Failed to resolve computed property type in interface '%s'. Using Any.\n", node.Name.Value)
				propType = types.Any
			}

			// Try to extract a constant property name from the computed expression
			computedName := c.extractConstantPropertyName(prop.ComputedName)
			if computedName != "" {
				// We can resolve this to a concrete property name
				interfaceType.SetProperty(computedName, propType)
				setReadonlyProperty(interfaceType, computedName, prop.Readonly)
				if prop.Optional {
					optionalProperties[computedName] = true
				}
				if checkerDebug {
					debugPrintf("// [Checker Interface P1] Interface '%s' has computed property '%s': %s\n",
						node.Name.Value, computedName, propType.String())
				}
			} else {
				// Dynamic computed property - treat as index signature for now
				// TODO: Better handling of dynamic computed properties
				debugPrintf("// [Checker Interface P1] Interface '%s' has dynamic computed property, treating as index signature\n", node.Name.Value)
				keyType := types.String // Assume string keys for now
				if c.computedKeyIsSymbol(prop.ComputedName) {
					// FIXME: a unique symbol key names one member; it is
					// approximated by a symbol index signature, which at
					// least leaves the string-named members alone.
					keyType = types.Symbol
				}
				indexSignature := &types.IndexSignature{
					KeyType:   keyType,
					Synthetic: true,
					ValueType: propType,
				}
				indexSignatures = append(indexSignatures, indexSignature)
			}
		} else if prop.Name == nil {
			// This is a call signature: (): T
			// Store as a CallSignature on the ObjectType so IsCallable() returns true
			// and call expressions properly resolve the return type.
			propType := c.resolveTypeAnnotation(prop.Type)
			if propType == nil {
				propType = types.Any
			}
			if checkerDebug {
				debugPrintf("// [Checker Interface P1] Interface '%s' has call signature: %s\n", node.Name.Value, propType.String())
			}
			if sigs := c.extractCallSignaturesFromType(propType); len(sigs) > 0 {
				callSignatures = append(callSignatures, sigs...)
			} else {
				// Fallback: create a simple signature from the return type
				sig := &types.Signature{ReturnType: propType}
				callSignatures = append(callSignatures, sig)
			}
		} else {
			propType := c.resolveTypeAnnotation(prop.Type)
			if propType == nil {
				debugPrintf("// [Checker Interface P1] Failed to resolve type for property '%s' in interface '%s'. Using Any.\n", prop.Name.Value, node.Name.Value)
				propType = types.Any
			}

			// A member declared again merges into an overload set; one that
			// overrides an inherited member replaces it.
			if inherited[prop.Name.Value] {
				delete(inherited, prop.Name.Value)
			} else if existingType, exists := properties[prop.Name.Value]; exists {
				if mergedType, merged := mergeInterfaceFunctionMemberTypes(existingType, propType); merged {
					propType = mergedType
				}
				if checkerDebug {
					debugPrintf("// [Checker Interface P1] Interface '%s' overrides property '%s' (was: %s, now: %s)\n",
						node.Name.Value, prop.Name.Value, existingType.String(), propType.String())
				}
			}

			interfaceType.SetProperty(prop.Name.Value, propType)
			if tof, ok := propType.(*types.TypeofType); ok {
				c.deferredTypeofMembers = append(c.deferredTypeofMembers, deferredTypeofMember{obj: interfaceType, name: prop.Name.Value, query: tof})
			}
			interfaceType.SetPropertyDoc(prop.Name.Value, prop.Doc)
			setReadonlyProperty(interfaceType, prop.Name.Value, prop.Readonly)
			if prop.WriteType != nil {
				c.setAccessorWriteType(interfaceType, prop.Name.Value, c.resolveTypeAnnotation(prop.WriteType))
			}

			// Track optional properties
			if prop.Optional {
				optionalProperties[prop.Name.Value] = true
			} else {
				// Explicitly mark as not optional in case it was inherited as optional
				optionalProperties[prop.Name.Value] = false
			}
		}
	}

	// 3. Update the pre-registered ObjectType with index signatures and call signatures
	indexSignatures = append(append([]*types.IndexSignature(nil), previousIndexSignatures...), indexSignatures...)
	indexSignatures = inheritIndexSignatures(indexSignatures, extendedObjs)
	interfaceType.Materialize()
	interfaceType.IndexSignatures = indexSignatures
	interfaceTypeChecked, sigsChecked := interfaceType, indexSignatures
	c.deferRelationCheck(func() { c.checkInterfaceIndexConstraints(node, interfaceTypeChecked, sigsChecked) })
	c.checkInterfaceExtends(node, interfaceType, extendedObjs)
	if len(callSignatures) > 0 {
		interfaceType.Materialize()
		interfaceType.CallSignatures = append(interfaceType.CallSigs(), callSignatures...)
	}
	// An interface's call and construct signatures follow those of the
	// interfaces it extends (resolveObjectTypeMembers).
	for _, ext := range extendedObjs {
		interfaceType.Materialize()
		interfaceType.CallSignatures = appendNewSignatures(interfaceType.CallSigs(), ext.CallSigs())
		interfaceType.Materialize()
		interfaceType.ConstructSignatures = appendNewSignatures(interfaceType.ConstructSigs(), ext.ConstructSigs())
	}

	if checkerDebug {
		debugPrintf("// [Checker Interface P1] Finalized interface '%s' as type '%s' in env %p (inherited from %d interfaces)\n",
			node.Name.Value, interfaceType.String(), c.env, len(node.Extends))
	}
}

// checkGenericInterfaceDeclaration handles generic interface declarations
func (c *Checker) checkGenericInterfaceDeclaration(node *parser.InterfaceDeclaration) {
	var reopened *types.GenericType
	defer func() {
		c.markGenericComplete(node.Name.Value)
		if reopened != nil {
			// Instances made before this declaration (a reference earlier in
			// this file to the generic another file declared) take its
			// members too.
			c.refillInstances(reopened)
		}
	}()
	if checkerDebug {
		debugPrintf("// [Checker Interface P1] Processing generic interface '%s' with %d type parameters\n",
			node.Name.Value, len(node.TypeParameters))
	}

	var existingGeneric *types.GenericType
	var bodyType *types.ObjectType
	replaceNonGeneric := false
	if existingType, exists := c.env.ResolveTypeLocal(node.Name.Value); exists {
		switch existing := existingType.(type) {
		case *types.GenericType:
			existingGeneric = existing
			if c.instCache.reopen(existing) {
				reopened = existing
			}
			// tsc's areTypeParametersIdentical: a declaration may leave off
			// trailing parameters that have defaults.
			if n := len(node.TypeParameters); n > len(existing.TypeParameters) || n < minTypeArgumentCount(existing.TypeParameters) {
				c.reportInterfaceTypeParameterMismatch(existing, node)
				existingGeneric = nil
			}
			if existingBody, ok := existing.Body.(*types.ObjectType); ok {
				bodyType = existingBody
			}
		case *types.ObjectType:
			// A declaration without type parameters came first: the generic
			// one takes over its members when it needs no type arguments.
			if !allTypeParametersDefaulted(node.TypeParameters) {
				c.addErrorWithCode(node.Name, errors.TS2428, fmt.Sprintf("All declarations of '%s' must have identical type parameters.", node.Name.Value))
				return
			}
			bodyType = existing
			replaceNonGeneric = true
		}
	}

	// 1. Create or reuse type parameters before resolving constraints.
	// TypeScript permits later parameters in earlier constraints, e.g. <T extends U, U>.
	typeParams := make([]*types.TypeParameter, len(node.TypeParameters))
	if existingGeneric != nil {
		typeParams = existingGeneric.TypeParameters
		mismatch := false
		for i, param := range node.TypeParameters {
			if param.Name.Value != typeParams[i].Name {
				mismatch = true
			}
			param.SetComputedType(&types.TypeParameterType{Parameter: typeParams[i]})
		}
		if mismatch {
			c.reportInterfaceTypeParameterMismatch(existingGeneric, node)
			// Check this declaration's body against its own parameter names
			// without merging it.
			existingGeneric = nil
			bodyType = nil
			typeParams = make([]*types.TypeParameter, len(node.TypeParameters))
			for i, param := range node.TypeParameters {
				typeParams[i] = &types.TypeParameter{Name: param.Name.Value, Constraint: types.Any, Index: i}
				param.SetComputedType(&types.TypeParameterType{Parameter: typeParams[i]})
			}
		}
	} else {
		for i, param := range node.TypeParameters {
			typeParams[i] = &types.TypeParameter{
				Name:       param.Name.Value,
				Constraint: types.Any,
				Index:      i,
			}
			param.SetComputedType(&types.TypeParameterType{Parameter: typeParams[i]})
		}
	}

	// Create a new environment with type parameters available as TypeParameterType
	genericEnv := NewEnclosedEnvironment(c.env)
	for _, typeParam := range typeParams {
		genericEnv.DefineTypeParameter(typeParam.Name, typeParam)
		paramType := &types.TypeParameterType{
			Parameter: typeParam,
		}
		genericEnv.DefineTypeAlias(typeParam.Name, paramType)
	}

	// Register the generic interface before its constraints are resolved so a
	// constraint can mention the interface itself (`interface A<T extends A<T>>`).
	earlyDefined := false
	if existingGeneric == nil {
		if bodyType == nil {
			bodyType = &types.ObjectType{
				Properties:         make(map[string]types.Type),
				OptionalProperties: make(map[string]bool),
			}
		}
		earlyGeneric := &types.GenericType{Name: node.Name.Value, TypeParameters: typeParams, Body: bodyType}
		if replaceNonGeneric {
			c.env.ReplaceTypeAliasLocal(node.Name.Value, earlyGeneric)
			earlyDefined = true
		} else {
			earlyDefined = c.env.DefineTypeAlias(node.Name.Value, earlyGeneric)
		}
		if earlyDefined {
			c.recordGenericInterfaceDecl(earlyGeneric, node)
		}
	}

	savedEnv := c.env
	c.env = genericEnv
	for i, param := range node.TypeParameters {
		typeParam := typeParams[i]

		if param.Constraint != nil {
			c.checkTypeRefDefined(param.Constraint)
			if constraintType := c.resolveTypeAnnotation(param.Constraint); constraintType != nil {
				if existingGeneric != nil && typeParam.Constraint != nil && !typeParam.Constraint.Equals(constraintType) {
					c.addErrorWithCode(node.Name, errors.TS2428, fmt.Sprintf("All declarations of '%s' must have identical type parameters.", node.Name.Value))
				}
				typeParam.SetConstraint(constraintType)
			}
		}

		if param.DefaultType != nil {
			if defaultType := c.resolveTypeAnnotation(param.DefaultType); defaultType != nil {
				if existingGeneric != nil && typeParam.Default != nil && !typeParam.Default.Equals(defaultType) {
					c.addErrorWithCode(node.Name, errors.TS2428, fmt.Sprintf("All declarations of '%s' must have identical type parameters.", node.Name.Value))
				}
				typeParam.Default = defaultType

				if typeParam.Constraint != nil && !c.satisfiesTypeArgConstraint(defaultType, typeParam.Constraint)() {
					c.addError(param.DefaultType, fmt.Sprintf("default type '%s' does not satisfy constraint '%s'", defaultType.String(), typeParam.Constraint.String()))
				}
			}
		}
	}
	c.env = savedEnv

	// Save current environment and switch to generic environment
	savedThisType := c.currentThisType
	c.env = genericEnv

	// Build the ObjectType body with TypeParameterType references
	if bodyType == nil {
		bodyType = &types.ObjectType{
			Properties:         make(map[string]types.Type),
			OptionalProperties: make(map[string]bool),
			IsInterface:        true,
		}
	}
	if bodyType.Props() == nil {
		bodyType.Materialize()
		bodyType.Properties = make(map[string]types.Type)
	}
	if bodyType.OptionalProps() == nil {
		bodyType.Materialize()
		bodyType.OptionalProperties = make(map[string]bool)
	}
	if bodyType.ClassMeta == nil {
		bodyType.IsInterface = true
	}
	nameGenericType(bodyType, node.Name.Value, typeParams)
	properties := bodyType.Props()
	optionalProperties := bodyType.OptionalProps()
	indexSignatures := bodyType.IndexSigs()
	callSignatures := bodyType.CallSigs()
	var extendedObjs []*types.ObjectType
	c.currentThisType = bodyType
	// Members copied from the bases are overridden, not overloaded, by a
	// redeclaration here.
	inheritedNames := make(map[string]bool)

	// Handle extends clause with generic environment
	for baseIndex, extendedInterfaceExpr := range node.Extends {
		generic, _ := c.lookupTypeNoPending(node.Name.Value).(*types.GenericType)
		if c.deferUndeclaredBase(node, baseIndex, bodyType, generic) {
			continue
		}
		// Resolve the extended interface type expression in the generic environment first
		extendedType := c.resolveTypeAnnotation(extendedInterfaceExpr)
		if extendedType == nil {
			// If resolution fails in generic environment, restore original and try again
			savedEnvTemp := c.env
			c.env = savedEnv
			extendedType = c.resolveTypeAnnotation(extendedInterfaceExpr)
			c.env = savedEnvTemp
		}
		if extendedType == nil {
			continue // Skip unresolved extended interfaces
		}

		if id, ok := extendedInterfaceExpr.(*parser.Identifier); ok && extendedType == types.Any &&
			c.globalScope != nil && c.globalScope.typeAliases[id.Value] == types.Any {
			// A lib global no file has declared yet: inherit its members
			// once one does.
			c.recordLateBase(bodyType, id.Value)
		}
		if extendedObjectType, ok := c.resolveExtendedInterfaceObjectType(extendedType); ok {
			extendedObjs = append(extendedObjs, extendedObjectType)
			c.recordDerived(extendedObjectType, bodyType)
			c.keepClassBaseForAccess(bodyType, extendedObjectType)
			rb := newThisRebind(extendedObjectType, bodyType)
			// A class base brings its own base's members too.
			forEachEffectiveMember(extendedObjectType, func(owner *types.ObjectType, propName string) {
				propType := owner.Props()[propName]
				if _, own := properties[propName]; !own {
					inheritedNames[propName] = true
				}
				bodyType.SetProperty(propName, c.rebindThisType(propType, rb))
				if owner.OptionalProps() != nil && owner.OptionalProps()[propName] {
					optionalProperties[propName] = true
				}
			})
		}
	}

	// Process interface properties with TypeParameterType references
	for _, prop := range node.Properties {
		if prop.IsIndexSignature {
			// Handle index signature: [key: KeyType]: ValueType
			keyType := c.resolveTypeAnnotation(prop.KeyType)
			if keyType == nil {
				keyType = types.String
			}

			valueType := c.resolveTypeAnnotation(prop.ValueType)
			if valueType == nil {
				valueType = types.Any
			}

			indexSignature := &types.IndexSignature{
				KeyType:   keyType,
				ValueType: valueType,
				ParamName: identName(prop.KeyName),
			}
			c.reportDuplicateIndexSignature(prop.KeyName, indexSignatures, indexSignature)
			indexSignatures = append(indexSignatures, indexSignature)
		} else if prop.IsConstructorSignature {
			constructorType := c.resolveTypeAnnotation(prop.Type)
			if constructorType == nil {
				constructorType = types.Any
			}
			if sigs := c.extractConstructSignaturesFromType(constructorType); len(sigs) > 0 {
				bodyType.Materialize()
				bodyType.ConstructSignatures = append(bodyType.ConstructSigs(), sigs...)
			} else {
				bodyType.SetProperty("new", constructorType)
			}
		} else if prop.IsComputedProperty {
			// [expr]: Type, as in the non-generic path.
			if prop.ComputedName != nil {
				c.deferredComputedKeyChecks = append(c.deferredComputedKeyChecks, deferredComputedKeyCheck{ownTypeParams: typeParams, expr: prop.ComputedName, env: c.env})
				if isNonBindableDynamicName(prop.ComputedName) {
					c.addErrorAtStart(prop.ComputedName, errors.TS1169, "A computed property name in an interface must refer to an expression whose type is a literal type or a 'unique symbol' type.")
				}
			}
			propType := c.resolveTypeAnnotation(prop.Type)
			if propType == nil {
				propType = types.Any
			}
			if computedName := c.extractConstantPropertyName(prop.ComputedName); computedName != "" {
				bodyType.SetProperty(computedName, propType)
				setReadonlyProperty(bodyType, computedName, prop.Readonly)
				if prop.Optional {
					optionalProperties[computedName] = true
				}
			} else {
				keyType := types.String
				if c.computedKeyIsSymbol(prop.ComputedName) {
					// FIXME: approximates the unique symbol member (see
					// checkInterfaceDeclaration).
					keyType = types.Symbol
				}
				indexSignatures = append(indexSignatures, &types.IndexSignature{
					KeyType:   keyType,
					Synthetic: true,
					ValueType: propType,
				})
			}
		} else if prop.Name == nil {
			propType := c.resolveTypeAnnotation(prop.Type)
			if propType == nil {
				propType = types.Any
			}
			if sigs := c.extractCallSignaturesFromType(propType); len(sigs) > 0 {
				callSignatures = append(callSignatures, sigs...)
			} else {
				bodyType.SetProperty("__call", propType)
			}
		} else {
			propType := c.resolveTypeAnnotation(prop.Type)
			if propType == nil {
				propType = types.Any
			}
			if existingType, exists := properties[prop.Name.Value]; exists && !inheritedNames[prop.Name.Value] {
				if mergedType, merged := mergeInterfaceFunctionMemberTypes(existingType, propType); merged {
					propType = mergedType
				}
			}
			delete(inheritedNames, prop.Name.Value)
			bodyType.SetProperty(prop.Name.Value, propType)
			bodyType.SetPropertyDoc(prop.Name.Value, prop.Doc)
			if prop.WriteType != nil {
				c.setAccessorWriteType(bodyType, prop.Name.Value, c.resolveTypeAnnotation(prop.WriteType))
			}
			if prop.Optional {
				optionalProperties[prop.Name.Value] = true
			}
		}
	}

	indexSignatures = inheritIndexSignatures(indexSignatures, extendedObjs)
	bodyType.Materialize()
	bodyType.IndexSignatures = indexSignatures
	bodyType.Materialize()
	bodyType.CallSignatures = callSignatures
	for _, ext := range extendedObjs {
		bodyType.Materialize()
		bodyType.CallSignatures = appendNewSignatures(bodyType.CallSigs(), ext.CallSigs())
		bodyType.Materialize()
		bodyType.ConstructSignatures = appendNewSignatures(bodyType.ConstructSigs(), ext.ConstructSigs())
	}
	bodyTypeChecked, sigsChecked := bodyType, indexSignatures
	c.deferRelationCheck(func() { c.checkInterfaceIndexConstraints(node, bodyTypeChecked, sigsChecked) })
	c.checkInterfaceExtends(node, bodyType, extendedObjs)

	// Restore environment
	c.env = savedEnv
	c.currentThisType = savedThisType

	if existingGeneric != nil {
		existingGeneric.Body = bodyType
		if checkerDebug {
			debugPrintf("// [Checker Interface P1] Merged generic interface '%s' with %d type parameters in env %p\n",
				node.Name.Value, len(typeParams), c.env)
		}
		return
	}

	if earlyDefined {
		return
	}

	// 3. Create the GenericType
	genericType := &types.GenericType{
		Name:           node.Name.Value,
		TypeParameters: typeParams,
		Body:           bodyType,
	}

	// 4. Define in environment
	if !c.env.DefineTypeAlias(node.Name.Value, genericType) {
		debugPrintf("// [Checker Interface P1] WARNING: DefineTypeAlias failed for generic interface '%s'.\n", node.Name.Value)
	} else {
		if checkerDebug {
			debugPrintf("// [Checker Interface P1] Defined generic interface '%s' with %d type parameters in env %p\n",
				node.Name.Value, len(typeParams), c.env)
		}
	}
}

func mergeInterfaceFunctionMemberTypes(existingType, incomingType types.Type) (types.Type, bool) {
	existingSigs, existingOK := interfaceMemberCallSignatures(existingType)
	incomingSigs, incomingOK := interfaceMemberCallSignatures(incomingType)
	if !existingOK || !incomingOK {
		return nil, false
	}

	merged := types.NewObjectType()
	merged.Materialize()
	merged.CallSignatures = append(merged.CallSigs(), existingSigs...)
	merged.Materialize()
	merged.CallSignatures = append(merged.CallSigs(), incomingSigs...)
	return merged, true
}

func interfaceMemberCallSignatures(t types.Type) ([]*types.Signature, bool) {
	switch typ := t.(type) {
	case *types.ObjectType:
		if len(typ.CallSigs()) == 0 {
			return nil, false
		}
		return typ.CallSigs(), true
	case *types.GenericType:
		if body, ok := typ.Body.(*types.ObjectType); ok && len(body.CallSigs()) > 0 {
			return body.CallSigs(), true
		}
	}
	return nil, false
}

// thisRebind rebinds the members an interface `to` inherits from `from`: a
// reference to from becomes one to to, in copies of the objects it is
// reachable from. One thisRebind serves every member inherited from from, so
// an object reached from several members is copied once, and a graph found
// not to reach from is not searched again.
type thisRebind struct {
	from, to *types.ObjectType
	visited  map[types.Type]types.Type
	reach    *types.Reacher
	// this replaces from: to, or the polymorphic this when to is a class
	// instance type (an interface merged into a class), whose `this` is the
	// receiver's type.
	this types.Type
	// copies counts the objects copied so far.
	copies int
}

// maxThisRebindCopies bounds the copy: members of lazily substituted
// instantiations are fresh objects on every expansion, so a recursive generic
// (fastify's instance and route types) never meets visited again.
// FIXME: tsc instantiates `this` lazily instead of copying; past the bound
// an object keeps its old `this`.
const maxThisRebindCopies = 2000

func newThisRebind(from, to *types.ObjectType) *thisRebind {
	var this types.Type = to
	if to != nil && to.ClassMeta != nil && to.ClassMeta.IsClassInstance {
		this = &types.TypeParameterType{Parameter: types.PolymorphicThis}
	}
	return &thisRebind{from: from, to: to, visited: make(map[types.Type]types.Type), reach: types.NewReacher(from), this: this}
}

func (c *Checker) rebindThisType(t types.Type, rb *thisRebind) types.Type {
	from, to, visited := rb.from, rb.to, rb.visited
	if t == nil {
		return nil
	}
	if t == from {
		return rb.this
	}

	switch typ := t.(type) {
	case *types.ArrayType:
		return &types.ArrayType{ElementType: c.rebindThisType(typ.ElementType, rb)}

	case *types.ObjectType:
		if replacement, exists := visited[typ]; exists {
			return replacement
		}
		// The declaration being filled (`interface BB extends AA<AA<BB>>`
		// reaches BB itself) and any other placeholder are kept by
		// identity, as is every object `from` is not reachable from: a copy
		// would detach them from their declarations and generics.
		// A class instance type is nominal (#private members) and its `this`
		// is the class's own, so it is never copied either.
		if typ == to || typ.Pending || typ.ClassMeta != nil || !rb.reach.Reaches(typ) {
			visited[typ] = typ
			return typ
		}
		if rb.copies >= maxThisRebindCopies {
			return typ
		}
		rb.copies++

		result := &types.ObjectType{
			Properties:         make(map[string]types.Type),
			PropertyDocs:       typ.PropertyDocs,
			Doc:                typ.Doc,
			OptionalProperties: make(map[string]bool),
			ReadOnlyProperties: make(map[string]bool),
			IsReflectIntrinsic: typ.IsReflectIntrinsic,
		}
		visited[typ] = result
		typ.CopyDisplay(result, func(a types.Type) types.Type { return c.rebindThisType(a, rb) })

		for _, propName := range typ.PropertyNames() {
			propType := typ.Props()[propName]
			result.SetProperty(propName, c.rebindThisType(propType, rb))
		}
		for propName, isOptional := range typ.OptionalProps() {
			result.OptionalProps()[propName] = isOptional
		}
		for propName, isReadOnly := range typ.ReadOnlyProps() {
			result.ReadOnlyProps()[propName] = isReadOnly
		}
		typ.CopyWriteTypes(result, func(t types.Type) types.Type { return c.rebindThisType(t, rb) })
		for _, baseType := range typ.Bases() {
			result.Materialize()
			result.BaseTypes = append(result.Bases(), c.rebindThisType(baseType, rb))
		}
		if typ.IndexSigs() != nil {
			result.Materialize()
			result.IndexSignatures = make([]*types.IndexSignature, len(typ.IndexSigs()))
			for i, sig := range typ.IndexSigs() {
				result.IndexSigs()[i] = &types.IndexSignature{
					ParamName:      sig.ParamName,
					KeyType:        c.rebindThisType(sig.KeyType, rb),
					ValueType:      c.rebindThisType(sig.ValueType, rb),
					IsMapped:       sig.IsMapped,
					TypeParameter:  sig.TypeParameter,
					ConstraintType: c.rebindThisType(sig.ConstraintType, rb),
				}
			}
		}
		result.Materialize()
		result.CallSignatures = c.rebindSignaturesThisType(typ.CallSigs(), rb)
		result.Materialize()
		result.ConstructSignatures = c.rebindSignaturesThisType(typ.ConstructSigs(), rb)
		if typ.ClassMeta != nil {
			// A full copy: SourceClassName and the inheritance fields drive
			// protected/private access checks on an instantiated generic class (#613).
			meta := *typ.ClassMeta
			result.ClassMeta = &meta
		}

		return result

	case *types.UnionType:
		newTypes := make([]types.Type, len(typ.Types))
		for i, memberType := range typ.Types {
			newTypes[i] = c.rebindThisType(memberType, rb)
		}
		return types.NewUnionType(newTypes...)

	case *types.IntersectionType:
		newTypes := make([]types.Type, len(typ.Types))
		for i, memberType := range typ.Types {
			newTypes[i] = c.rebindThisType(memberType, rb)
		}
		return types.NewIntersectionType(newTypes...)

	case *types.TupleType:
		newElementTypes := make([]types.Type, len(typ.ElementTypes))
		for i, elementType := range typ.ElementTypes {
			newElementTypes[i] = c.rebindThisType(elementType, rb)
		}
		cp := *typ
		cp.ElementTypes = newElementTypes
		cp.RestElementType = c.rebindThisType(typ.RestElementType, rb)
		return &cp

	case *types.GenericType:
		// A generic method (`on<K>(...): this`).
		if body := c.rebindThisType(typ.Body, rb); body != typ.Body {
			cp := *typ
			cp.Body = body
			return &cp
		}

	case *types.InstantiatedType:
		// `optional(): ZodOptional<this>`.
		if args, changed := c.rebindThisTypes(typ.TypeArguments, rb); changed {
			return types.NewInstantiatedType(typ.Generic, args)
		}

	case *types.GenericTypeAliasForwardReference:
		// The same, naming a generic declared later.
		if args, changed := c.rebindThisTypes(typ.TypeArguments, rb); changed {
			cp := *typ
			cp.TypeArguments = args
			return &cp
		}
	}

	return t
}

// rebindThisTypes rebinds each of ts, reporting whether any changed.
func (c *Checker) rebindThisTypes(ts []types.Type, rb *thisRebind) ([]types.Type, bool) {
	var out []types.Type
	for i, t := range ts {
		r := c.rebindThisType(t, rb)
		if r != t && out == nil {
			out = append(make([]types.Type, 0, len(ts)), ts[:i]...)
		}
		if out != nil {
			out = append(out, r)
		}
	}
	return out, out != nil
}

func (c *Checker) rebindSignaturesThisType(signatures []*types.Signature, rb *thisRebind) []*types.Signature {
	if signatures == nil {
		return nil
	}

	result := make([]*types.Signature, len(signatures))
	for i, sig := range signatures {
		newParamTypes := make([]types.Type, len(sig.ParameterTypes))
		for j, paramType := range sig.ParameterTypes {
			newParamTypes[j] = c.rebindThisType(paramType, rb)
		}
		result[i] = &types.Signature{
			TypeParameters:    sig.TypeParameters,
			ParameterNames:    sig.ParameterNames,
			ParameterTypes:    newParamTypes,
			ReturnType:        c.rebindThisType(sig.ReturnType, rb),
			OptionalParams:    sig.OptionalParams,
			IsVariadic:        sig.IsVariadic,
			StrictVariance:    sig.StrictVariance,
			IsMethodDecl:      sig.IsMethodDecl,
			RestParameterType: c.rebindThisType(sig.RestParameterType, rb),
		}
	}
	return result
}

func (c *Checker) checkSwitchStatement(node *parser.SwitchStatement) {
	// 1. Visit the switch expression
	c.visit(node.Expression)
	switchExprType := node.Expression.GetComputedType()
	if switchExprType == nil {
		switchExprType = types.Any // Default to Any if expression check failed
	}
	widenedSwitchExprType := c.rel.GetWidenedType(switchExprType)

	// 2. Visit cases
	for _, caseClause := range node.Cases {
		if caseClause.Condition != nil {
			// Visit case condition
			c.visit(caseClause.Condition)
			caseCondType := caseClause.Condition.GetComputedType()
			if caseCondType == nil {
				caseCondType = types.Any // Default to Any on error
			}
			widenedCaseCondType := c.rel.GetWidenedType(caseCondType)

			// --- Basic Comparability Check --- (Simplified for now)
			// Allow comparison if either is Any/Unknown or if they are the same primitive type.
			// This is not perfect for === semantics but catches basic errors.
			isAny := widenedSwitchExprType == types.Any || widenedCaseCondType == types.Any
			isUnknown := widenedSwitchExprType == types.Unknown || widenedCaseCondType == types.Unknown
			// Check for function types (unified ObjectType with call signatures)
			switchObjCallable := false
			caseObjCallable := false
			if switchObj, ok := widenedSwitchExprType.(*types.ObjectType); ok {
				switchObjCallable = switchObj.IsCallable()
			}
			if caseObj, ok := widenedCaseCondType.(*types.ObjectType); ok {
				caseObjCallable = caseObj.IsCallable()
			}
			isSwitchFunc := switchObjCallable
			isCaseFunc := caseObjCallable
			_, isSwitchArray := widenedSwitchExprType.(*types.ArrayType)
			_, isCaseArray := widenedCaseCondType.(*types.ArrayType)

			incompatible := false
			if (isSwitchFunc != isCaseFunc) && !isAny && !isUnknown {
				incompatible = true // Can't compare func and non-func (unless any/unknown)
			}
			if (isSwitchArray != isCaseArray) && !isAny && !isUnknown {
				// Maybe allow comparing array to any/null/undefined? Needs refinement.
				// For now, treat array vs non-array as incompatible unless any/unknown involved.
				incompatible = true
			}
			// Add more checks? e.g., number vs string? Current VM might coerce.
			// Strict equality usually doesn't coerce, so maybe check primitives match?

			if incompatible {
				c.addError(caseClause.Condition, fmt.Sprintf("this case expression type (%s) is not comparable to the switch expression type (%s)", widenedCaseCondType, widenedSwitchExprType))
			} else if !isAny && !isUnknown && c.caseComparisonDecidable(switchExprType, caseCondType) && !c.typesHaveOverlap(switchExprType, caseCondType) {
				c.addErrorWithCode(caseClause.Condition, errors.TS2678, fmt.Sprintf(
					"Type '%s' is not comparable to type '%s'.", caseCondType.String(), switchExprType.String()))
			}
			// --- End Comparability Check ---
		}

	}

	// 3. Visit the bodies, each narrowed by the clauses that reach it (#615).
	// Each body runs in a scope seeded with the references the switch writes;
	// the clauses that leave the switch normally decide their types afterwards.
	originalEnv := c.env
	keys := writtenRefs(switchBodies(node)...)
	arms := make([]branchEnd, 0, len(node.Cases)+1)
	joinable := true // false once a clause breaks out from the middle
	hasDefault := false
	for i, caseClause := range node.Cases {
		if caseClause.Condition == nil {
			hasDefault = true
		}
		var clauseEnv *Environment
		if cond := switchClauseCondition(node, i); cond != nil {
			if narrowed := c.applyTypeNarrowingWithFallback(cond); narrowed != nil {
				clauseEnv = narrowed
			}
		}
		if len(keys) > 0 {
			// A body reached by falling through may start after any assignment.
			enteredByFallthrough := i > 0 && len(node.Cases[i-1].Body.Statements) > 0 && clauseMayFallThrough(node.Cases[i-1].Body)
			clauseEnv = c.seedBranchEnvWith(clauseEnv, keys, enteredByFallthrough)
		}
		if clauseEnv != nil {
			c.env = clauseEnv
		}
		// Visit case body (BlockStatement, handles its own scope)
		c.switchDepth++
		c.visit(caseClause.Body)
		c.switchDepth--
		endEnv := clauseEnv
		if endEnv == nil {
			endEnv = originalEnv
		}
		c.env = originalEnv

		// Which path out of the switch does this clause provide?
		last := i == len(node.Cases)-1
		switch {
		case breaksOnlyAtEnd(caseClause.Body):
			arms = append(arms, branchEnd{env: endEnv, terminates: false})
		case last && !blockAlwaysTerminates(caseClause.Body) && !hasBreak(caseClause.Body):
			arms = append(arms, branchEnd{env: endEnv, terminates: false})
		case hasBreak(caseClause.Body):
			joinable = false // a break from the middle: not modelled
		default:
			arms = append(arms, branchEnd{env: endEnv, terminates: true})
		}
	}
	// The switch subject (and the union a discriminant belongs to) is
	// narrowed after the switch by the clauses that leave it normally, plus
	// the path on which no case matched.
	subjectKeys := c.switchSubjectKeys(node)
	allKeys := append(append([]string{}, keys...), subjectKeys...)
	if !hasDefault {
		var noMatchEnv *Environment
		if cond := switchNoMatchCondition(node); cond != nil && len(subjectKeys) > 0 {
			noMatchEnv = c.applyTypeNarrowingWithFallback(cond)
		}
		exhaustive := c.switchCoversAll(node, switchExprType) || noMatchEnv != nil && narrowsToNever(noMatchEnv, subjectKeys)
		switch {
		case !exhaustive:
			env := noMatchEnv
			if env == nil {
				env = originalEnv
			}
			arms = append(arms, branchEnd{env: env, terminates: false})
		case noMatchEnv != nil && !hasLiveArm(arms):
			// Nothing leaves the switch: what follows is unreachable and
			// sees the subject as never, as tsc's flow analysis does.
			arms = append(arms, branchEnd{env: noMatchEnv, terminates: false})
		}
	}
	if len(allKeys) > 0 {
		if joinable {
			c.joinBranches(originalEnv, allKeys, arms)
		} else if len(keys) > 0 {
			c.resetToDeclared(originalEnv, keys)
		}
	}

	// Switch statements don't produce a value themselves
	// node.SetComputedType(types.Void) // Remove this line
}

// switchClauseCondition is the condition under which the body of clause i
// runs, for narrowing: `expr === v` for a case, joined with || across the
// empty clauses that fall into it (`case "a": case "b":`), and for default
// `expr !== v1 && expr !== v2 ...` over every case. nil when a non-empty
// body can fall through into it, or default shares a group with cases -
// then the body is reachable more ways than the condition says.
func switchClauseCondition(node *parser.SwitchStatement, i int) parser.Expression {
	start := i
	for start > 0 && len(node.Cases[start-1].Body.Statements) == 0 {
		start--
	}
	if start > 0 && clauseMayFallThrough(node.Cases[start-1].Body) {
		return nil
	}
	op := func(tok *lexer.Token, l parser.Expression, o string, r parser.Expression) parser.Expression {
		return &parser.InfixExpression{Token: tok, Left: l, Operator: o, Right: r}
	}
	var cond parser.Expression
	for j := start; j <= i; j++ {
		cc := node.Cases[j]
		if cc.Condition == nil {
			if start != i {
				return nil
			}
			// default: none of the cases matched
			for _, other := range node.Cases {
				if other.Condition == nil {
					continue
				}
				ne := op(other.Token, node.Expression, "!==", other.Condition)
				if cond == nil {
					cond = ne
				} else {
					cond = op(other.Token, cond, "&&", ne)
				}
			}
			return cond
		}
		eq := op(cc.Token, node.Expression, "===", cc.Condition)
		if cond == nil {
			cond = eq
		} else {
			cond = op(cc.Token, cond, "||", eq)
		}
	}
	return cond
}

// switchSubjectKeys are the references a switch narrows: its expression and,
// for a discriminant (`switch (x.kind)`), the object it discriminates.
func (c *Checker) switchSubjectKeys(node *parser.SwitchStatement) []string {
	var keys []string
	if key := expressionToNarrowingKey(node.Expression); key != "" {
		keys = append(keys, key)
	}
	for _, cc := range node.Cases {
		if cc.Condition == nil {
			continue
		}
		cond := &parser.InfixExpression{Token: cc.Token, Left: node.Expression, Operator: "===", Right: cc.Condition}
		if g := c.detectTypeGuard(cond); g != nil && g.VariableName != "" && (len(keys) == 0 || g.VariableName != keys[0]) {
			keys = append(keys, g.VariableName)
		}
		break
	}
	return keys
}

// switchNoMatchCondition is `expr !== v1 && expr !== v2 ...` over every case:
// the condition under which a switch without default runs no clause.
func switchNoMatchCondition(node *parser.SwitchStatement) parser.Expression {
	var cond parser.Expression
	for _, cc := range node.Cases {
		if cc.Condition == nil {
			continue
		}
		ne := &parser.InfixExpression{Token: cc.Token, Left: node.Expression, Operator: "!==", Right: cc.Condition}
		if cond == nil {
			cond = ne
		} else {
			cond = &parser.InfixExpression{Token: cc.Token, Left: cond, Operator: "&&", Right: ne}
		}
	}
	return cond
}

// narrowsToNever reports whether env narrows one of keys to never.
func narrowsToNever(env *Environment, keys []string) bool {
	for _, k := range keys {
		if typeOfRefIn(env, k) == types.Never {
			return true
		}
	}
	return false
}

func hasLiveArm(arms []branchEnd) bool {
	for _, a := range arms {
		if !a.terminates {
			return true
		}
	}
	return false
}

// clauseMayFallThrough reports whether control can run off the end of a
// non-empty case body into the next clause.
func clauseMayFallThrough(body *parser.BlockStatement) bool {
	if body == nil || len(body.Statements) == 0 {
		return true
	}
	switch body.Statements[len(body.Statements)-1].(type) {
	case *parser.BreakStatement, *parser.ReturnStatement, *parser.ThrowStatement, *parser.ContinueStatement:
		return false
	}
	return !blockAlwaysTerminates(body)
}

func (c *Checker) checkForStatement(node *parser.ForStatement) {
	// --- UPDATED: Handle For Statement Scope ---
	// 1. Create a new enclosed environment for the loop
	originalEnv := c.env
	loopEnv := NewEnclosedEnvironment(originalEnv)
	c.env = loopEnv
	debugPrintf("// [Checker ForStmt] Created loop scope %p (outer: %p)\n", loopEnv, originalEnv)

	// 2. Visit parts within the loop scope
	if init, ok := node.Initializer.(*parser.ExpressionStatement); ok {
		c.markUnusedResult(init.Expression)
	}
	c.markUnusedResult(node.Update)
	c.visit(node.Initializer)
	c.visit(node.Condition)
	// The update runs after the body, so it sees the body's assignments;
	// a continue would join other states in, so keep the head order then.
	updateLast := !loopHasContinue(node.Body)
	if !updateLast {
		c.visit(node.Update)
	}
	c.loopDepth++
	c.visitNarrowedBy(node.Condition, node.Body)
	c.loopDepth--
	if updateLast {
		c.visit(node.Update)
	}

	// 3. Restore the outer environment
	c.env = originalEnv
	debugPrintf("// [Checker ForStmt] Restored outer scope %p (from %p)\n", originalEnv, loopEnv)

}

func (c *Checker) checkForOfStatement(node *parser.ForOfStatement) {
	// Handle for...of statement scope
	if node == nil {
		c.addError(nil, "nil ForOfStatement node")
		return
	}

	// TS1106: bare 'async' identifier (not parenthesized) on LHS of non-async for-of is ambiguous
	// For bare async: parseForStatementOrForOf stores ExpressionStatement{Token: asyncToken, ...}
	// so Token.Type == ASYNC. For parenthesized (async): the token stored after parseExpression
	// is the closing ')' (RPAREN), not LPAREN. Only emit for bare ASYNC token.
	if !node.IsAsync {
		if exprStmt, ok := node.Variable.(*parser.ExpressionStatement); ok {
			if ident, ok := exprStmt.Expression.(*parser.Identifier); ok && ident.Value == "async" {
				if exprStmt.Token.Type == lexer.ASYNC {
					c.addErrorWithCode(ident, "TS1106", "The left-hand side of a 'for...of' statement may not be 'async'.")
				}
			}
		}
	}

	if node.IsAsync {
		c.checkForAwaitFormat(node)
	}
	// for-await-of can only be used in async contexts
	if node.IsAsync && !c.isInAsyncContext() && !c.inStaticBlock() { // the parser reports TS18038 there
		debugPrintf("// [Checker ForOfStmt] IsAsync check: node.IsAsync=%v, c.inAsyncFunction=%v, c.inGeneratorFunction=%v\n", node.IsAsync, c.inAsyncFunction, c.inGeneratorFunction)
		c.addErrorWithCode(node, "TS1103", "'for await' loops are only allowed within async functions and at the top levels of modules.")
		return
	}
	if node.IsAsync && c.functionNestingDepth == 0 && c.tscCompat {
		// checkGrammarForInOrForOfStatement at the top level
		if !c.isModule {
			c.addErrorWithCode(node, "TS1431", "'for await' loops are only allowed at the top level of a file when that file is a module, but this file has no imports or exports. Consider adding an empty 'export {}' to make this file a module.")
		}
		if c.topLevelAwaitDisallowed {
			c.addErrorWithCode(node, "TS1432", "Top-level 'for await' loops are only allowed when the 'module' option is set to 'es2022', 'esnext', 'system', 'node16', 'node18', 'node20', 'nodenext', or 'preserve', and the 'target' option is set to 'es2017' or higher.")
		}
	}

	c.checkForOfSelfReference(node)
	originalEnv := c.env
	loopEnv := NewEnclosedEnvironment(originalEnv)
	c.env = loopEnv
	c.preRegisterBlockScoped([]parser.Statement{node.Variable})
	debugPrintf("// [Checker ForOfStmt] Created loop scope %p (outer: %p)\n", loopEnv, originalEnv)

	// Hoist var declarations out of the loop scope so they're visible in the
	// iterable expression - e.g. `for (var of of of)`, where the iterable `of`
	// must find `var of` in scope - and, since var is function-scoped, after the
	// loop as well. originalEnv is only the *immediately* enclosing scope, so
	// defining there left `{ for (var q of xs) {} } q` unresolvable one block
	// deeper; the function scope is the right home.
	if varStmt, ok := node.Variable.(*parser.VarStatement); ok && varStmt.Name != nil {
		c.declarationEnv(true).Define(varStmt.Name.Value, types.Any, false)
	}

	// Visit the iterable first to determine its type
	if node.Iterable != nil {
		endTDZ := c.beginLoopHeadTDZ(node.Variable)
		// tsc checks the iterable through the head's declaration
		// (checkRightHandSideOfForOf), so with an empty declaration list
		// (`for (var of X)`, TS1123) it is never checked.
		if vs, ok := node.Variable.(*parser.VarStatement); !ok || vs.Name != nil || len(vs.Declarations) > 0 {
			c.visit(node.Iterable)
		}
		endTDZ()
		iterableType := node.Iterable.GetComputedType()
		if iterableType == nil {
			iterableType = types.Any
		}
		iterableType = stripReadonlyArrays(iterableType)

		// Determine the element type from the iterable
		var elementType types.Type

		// For async iteration (for await...of), handle AsyncIterable and AsyncGenerator
		if node.IsAsync {
			// Check for AsyncGenerator type
			if c.isAsyncGeneratorType(iterableType) {
				// AsyncGenerator<T, TReturn, TNext> yields Promise<T>
				// For now, use Any as element type (will be awaited)
				elementType = types.Any
			} else if arrayType, ok := iterableType.(*types.ArrayType); ok {
				// Arrays can be async-iterated (each element is awaited)
				elementType = arrayType.ElementType
			} else if iterableType == types.Any {
				elementType = types.Any
			} else {
				// Should be AsyncIterable<T> or have Symbol.asyncIterator
				// FIXME: the element type is T of an AsyncIterable<T>
				// (asyncIterationYieldType); using it surfaces a class
				// relation gap (tRPC's EventSourcePolyfill vs EventSource).
				elementType = types.Any
			}
		} else {
			// Regular for...of (synchronous iteration)
			if c.reportDownlevelIteration(node.Iterable, iterableType, true) {
				elementType = types.Any
			} else if iterableType == types.Any {
				// Before the string test below, which `any` would pass (#636).
				elementType = types.Any
			} else if arrayType, ok := iterableType.(*types.ArrayType); ok {
				elementType = arrayType.ElementType
			} else if tuple, ok := iterableType.(*types.TupleType); ok && len(tuple.ElementTypes) > 0 {
				// A tuple yields the union of its element types.
				members := append([]types.Type(nil), tuple.ElementTypes...)
				if rest, isArr := tuple.RestElementType.(*types.ArrayType); isArr {
					members = append(members, rest.ElementType) // ...T[]
				} else if tuple.RestElementType != nil {
					members = append(members, types.Any)
				}
				elementType = types.NewUnionType(members...)
			} else if unionType, ok := iterableType.(*types.UnionType); ok {
				// Handle union types like T[] | undefined (common after optional property access)
				var elemTypes []types.Type
				for _, member := range unionType.Types {
					if at, ok := member.(*types.ArrayType); ok {
						elemTypes = append(elemTypes, at.ElementType)
					} else if member == types.String {
						elemTypes = append(elemTypes, types.String)
					}
					// Skip undefined/null members (they're non-iterable but guarded at runtime)
				}
				if len(elemTypes) == 1 {
					elementType = elemTypes[0]
				} else if len(elemTypes) > 1 {
					elementType = types.NewUnionType(elemTypes...)
				} else {
					elementType = types.Any
				}
				c.reportNotIterableFor(node.Iterable, iterableType, true)
			} else if iterableType == types.String || c.rel.IsAssignable(iterableType, types.String) {
				// String iteration yields individual characters (strings)
				// This handles both the general string type and string literal types
				elementType = types.String
			} else if iterableType == types.Any {
				elementType = types.Any
			} else if c.isGeneratorType(iterableType) || c.isSpreadableIterableType(iterableType) {
				elementType = c.getSpreadElementType(iterableType)
			} else {
				// Special case: if the iterable comes from a generator function call, assume it's iterable
				// This handles cases where generator functions haven't been fully resolved yet in multi-pass checking
				if callExpr, ok := node.Iterable.(*parser.CallExpression); ok {
					if ident, ok := callExpr.Function.(*parser.Identifier); ok {
						if c.generatorFunctions[ident.Value] {
							elementType = types.Any // Safe fallback for generator elements
							goto handleVariable
						}
					}
				}

				// Check if the type is assignable to Iterable<any>
				if iterableGeneric, found, _ := c.env.Resolve("Iterable"); found {
					if genericType, ok := iterableGeneric.(*types.GenericType); ok {
						// Create Iterable<any> to check assignability
						iterableAny := &types.InstantiatedType{
							Generic:       genericType,
							TypeArguments: []types.Type{types.Any},
						}

						if c.rel.IsAssignable(iterableType, iterableAny) {
							// It's iterable, but we can't easily extract the element type
							// For now, use Any as a safe fallback
							elementType = types.Any
						} else {
							// Not iterable
							c.reportNotIterableFor(node.Iterable, iterableType, true)
							elementType = types.Any
						}
					} else {
						// Iterable type exists but isn't a generic - something's wrong
						c.reportNotIterableFor(node.Iterable, iterableType, true)
						elementType = types.Any
					}
				} else {
					// No Iterable type found - fallback to old behavior
					c.reportNotIterableFor(node.Iterable, iterableType, true)
					elementType = types.Any
				}
			}
		}

	handleVariable:
		// Handle the variable declaration/assignment
		if node.Variable != nil {
			if letStmt, ok := node.Variable.(*parser.LetStatement); ok {
				// Define the loop variable with the element type
				if letStmt.Name != nil {
					c.env.Define(letStmt.Name.Value, elementType, false)
					letStmt.ComputedType = elementType
					letStmt.Name.SetComputedType(elementType)
				}
			} else if constStmt, ok := node.Variable.(*parser.ConstStatement); ok {
				// Define the loop variable with the element type
				if constStmt.Name != nil {
					c.env.Define(constStmt.Name.Value, elementType, true) // const = true
					constStmt.ComputedType = elementType
					constStmt.Name.SetComputedType(elementType)
				}
			} else if varStmt, ok := node.Variable.(*parser.VarStatement); ok {
				// Define the loop variable with the element type. var is
				// function-scoped, so it does not belong in the loop scope.
				if varStmt.Name != nil {
					c.typeLoopVar(varStmt.Name.Value, elementType)
					varStmt.ComputedType = elementType
					varStmt.Name.SetComputedType(elementType)
				}
			} else if arrayDestr, ok := node.Variable.(*parser.ArrayDestructuringDeclaration); ok {
				// Array destructuring: for(const [x, y] of arr)
				// Define each destructured variable with its type from the element
				c.reportNotIterable(arrayDestr, elementType)
				c.checkArrayDestructuringInForLoop(arrayDestr, elementType)
			} else if objDestr, ok := node.Variable.(*parser.ObjectDestructuringDeclaration); ok {
				// Object destructuring: for(const {x, y} of arr)
				c.checkObjectDestructuringInForLoop(objDestr, elementType)
			} else if exprStmt, ok := node.Variable.(*parser.ExpressionStatement); ok {
				// This is an existing variable being assigned to
				if exprStmt.Expression != nil {
					if ident, ok := exprStmt.Expression.(*parser.Identifier); ok {
						// Check if the variable exists and is assignable
						varType, _, exists := c.env.Resolve(ident.Value)
						if !exists {
							c.addCannotFindNameError(ident, c.env, ident.Value)
						} else if !c.rel.IsAssignable(elementType, varType) {
							c.addErrorWithCode(ident, errors.TS2322, fmt.Sprintf("Type '%s' is not assignable to type '%s'.", elementType.String(), varType.String()))
						} else if reduced := c.assignmentReducedType(c.declaredTypeOfRef(ident.Value), elementType); reduced != nil {
							// Each iteration assigns the element, so the body
							// sees the declared type narrowed by it.
							loopEnv.Define(ident.Value, reduced, false)
						}
						ident.SetComputedType(elementType)
					} else if isPropertyTarget(exprStmt.Expression) {
						// for (o.p of xs): each element is assigned to o.p.
						c.visit(exprStmt.Expression)
						// `of []` iterates never (tsc's never[]).
						if target := exprStmt.Expression.GetComputedType(); target != nil && !isEmptyArrayLiteral(node.Iterable) && !c.isAssignableWithExpansion(elementType, target) {
							c.reportNotAssignable(exprStmt.Expression, nil, elementType, target, headAssign)
						}
					} else {
						c.checkForOfAssignmentPattern(exprStmt.Expression, elementType)
					}
				}
			}
		}

		// Visit the body
		if node.Body != nil {
			c.loopDepth++
			c.visit(node.Body)
			c.loopDepth--
		}
	} else {
		c.addError(node, "for...of statement missing iterable expression")
	}

	// Restore the outer environment
	c.env = originalEnv
	debugPrintf("// [Checker ForOfStmt] Restored outer scope %p (from %p)\n", originalEnv, loopEnv)

}

// checkArrayDestructuringInForLoop type-checks array destructuring patterns in for-of/for-in loops
func (c *Checker) checkArrayDestructuringInForLoop(node *parser.ArrayDestructuringDeclaration, sourceType types.Type) {
	isVar := node.Token != nil && node.Token.Literal == "var"
	// For each element in the destructuring pattern, extract its type and define it
	for i, element := range node.Elements {
		var elemType types.Type

		// Try to extract element type from source (tuple or array)
		if tupleType, ok := sourceType.(*types.TupleType); ok && i < len(tupleType.ElementTypes) {
			elemType = tupleType.ElementTypes[i]
		} else if arrayType, ok := sourceType.(*types.ArrayType); ok {
			elemType = arrayType.ElementType
		} else {
			elemType = types.Any
		}

		// Handle rest elements
		if element.IsRest {
			// Rest elements get array type
			elemType = &types.ArrayType{ElementType: elemType}
		}

		// Apply default value type if present
		if element.Default != nil {
			c.visit(element.Default)
			defaultType := element.Default.GetComputedType()
			if defaultType != nil {
				elemType = defaultType
			}
		}

		// Define the variable(s) from the target
		c.defineDestructuringTarget(element.Target, elemType, node.IsConst, isVar)
	}
}

// checkObjectDestructuringInForLoop type-checks object destructuring patterns in for-of/for-in loops
func (c *Checker) checkObjectDestructuringInForLoop(node *parser.ObjectDestructuringDeclaration, sourceType types.Type) {
	isVar := node.Token != nil && node.Token.Literal == "var"
	// For each property in the destructuring pattern, extract its type and define it
	for _, prop := range node.Properties {
		var propType types.Type

		// Try to extract property type from source object
		if keyIdent, ok := prop.Key.(*parser.Identifier); ok {
			propKey := keyIdent.Value
			if isPrimitiveDestructuringSource(sourceType) {
				if pt := c.getPropertyTypeFromType(sourceType, propKey, false); pt != nil && pt != types.Never {
					propType = pt
				} else {
					c.addErrorWithCode(prop.Key, errors.TS2339, fmt.Sprintf("Property '%s' does not exist on type '%s'.", propKey, primitiveApparentName(sourceType)))
					propType = types.Any
				}
			} else if objType, ok := sourceType.(*types.ObjectType); ok {
				if pt, exists := objType.Props()[propKey]; exists {
					propType = pt
				} else {
					propType = types.Any
				}
			} else {
				propType = types.Any
			}
		} else {
			// Computed property - can't check statically
			propType = types.Any
		}

		// Apply default value type if present
		if prop.Default != nil {
			c.visit(prop.Default)
			defaultType := prop.Default.GetComputedType()
			if defaultType != nil {
				propType = defaultType
			}
		}

		// Define the variable from the target
		c.defineDestructuringTarget(prop.Target, propType, node.IsConst, isVar)
	}

	// Handle rest property
	if node.RestProperty != nil {
		// Rest gets the remaining object type (simplified as the source type for now)
		c.defineDestructuringTarget(node.RestProperty.Target, sourceType, node.IsConst, isVar)
	}
}

// defineDestructuringTarget defines variables from a destructuring target (handles nested patterns)
// defineDestructuringTarget defines the bindings of a for-of/for-in head's
// destructuring pattern. isVar routes them to the function scope, since `var` is
// function-scoped however deep the loop sits (see declarationEnv).
//
// Note this walker is shallower than checkDestructuringTargetForDeclaration: for
// a nested object pattern it reads prop.Key only, so a nested *renamed* target
// (`{f: {g: h}}`) binds g rather than h. Pre-existing, and not about scope.
func (c *Checker) defineDestructuringTarget(target parser.Expression, typ types.Type, isConst bool, isVar bool) {
	// A nested default or rest wraps the binding - see
	// unwrapNestedPatternTarget. Without this, `for (const [[x, ...ys]] of xs)`
	// and `for (const {a: [q = 5]} of xs)` silently bound nothing (this walk's
	// default case skips quietly), so the later read was TS2304.
	target, typ = c.unwrapNestedPatternTarget(target, typ)
	env := c.declarationEnv(isVar)
	switch t := target.(type) {
	case *parser.Identifier:
		// Simple identifier - define it
		env.Define(t.Value, typ, isConst)
		t.SetComputedType(typ)
	case *parser.ArrayLiteral:
		// Nested array destructuring - recursively handle
		for i, elem := range t.Elements {
			var elemType types.Type
			if tupleType, ok := typ.(*types.TupleType); ok && i < len(tupleType.ElementTypes) {
				elemType = tupleType.ElementTypes[i]
			} else if arrayType, ok := typ.(*types.ArrayType); ok {
				elemType = arrayType.ElementType
			} else {
				elemType = types.Any
			}
			c.defineDestructuringTarget(elem, elemType, isConst, isVar)
		}
	case *parser.ObjectLiteral:
		// Nested object destructuring - recursively handle
		for _, prop := range t.Properties {
			// A rest element nested inside the pattern (`{a: {b, ...rr}}`)
			// arrives as a SpreadElement in Key, so the identifier check below
			// would skip it silently and the later read would be "Cannot find
			// name 'rr'".
			if spread, isRest := prop.Key.(*parser.SpreadElement); isRest {
				c.defineDestructuringTarget(spread.Argument, c.nestedObjectPatternRestType(typ, t), isConst, isVar)
				continue
			}
			// Extract key name from the property
			if ident, ok := prop.Key.(*parser.Identifier); ok {
				var propType types.Type
				if objType, ok := typ.(*types.ObjectType); ok {
					if pt, exists := objType.Props()[ident.Value]; exists {
						propType = pt
					} else {
						propType = types.Any
					}
				} else {
					propType = types.Any
				}
				env.Define(ident.Value, propType, isConst)
				ident.SetComputedType(propType)
			}
		}
	default:
		// Unsupported target type - just skip
	}
}

func (c *Checker) checkForInStatement(node *parser.ForInStatement) {
	// Handle for...in statement scope
	if node == nil {
		c.addError(nil, "nil ForInStatement node")
		return
	}

	// TS2491: destructuring pattern on LHS of for-in is not allowed
	switch node.Variable.(type) {
	case *parser.ArrayDestructuringDeclaration, *parser.ObjectDestructuringDeclaration:
		c.addErrorWithCode(node.Variable, "TS2491", "The left-hand side of a 'for...in' statement cannot be a destructuring pattern.")
	}
	if arr, ok := node.Variable.(*parser.ArrayDestructuringDeclaration); ok {
		// The pattern still destructures the string key.
		c.reportDownlevelIteration(arr, types.String, false)
	}

	originalEnv := c.env
	loopEnv := NewEnclosedEnvironment(originalEnv)
	c.env = loopEnv
	c.preRegisterBlockScoped([]parser.Statement{node.Variable})
	debugPrintf("// [Checker ForInStmt] Created loop scope %p (outer: %p)\n", loopEnv, originalEnv)

	// Hoist var declarations out of the loop scope so they're visible in the
	// object expression, and - since var is function-scoped - after the loop as
	// well. See the matching comment in checkForOfStatement.
	if varStmt, ok := node.Variable.(*parser.VarStatement); ok && varStmt.Name != nil {
		c.declarationEnv(true).Define(varStmt.Name.Value, types.Any, false)
	}

	// Visit the object first to determine its type
	if node.Object != nil {
		endTDZ := c.beginLoopHeadTDZ(node.Variable)
		c.visit(node.Object)
		endTDZ()
		objectType := node.Object.GetComputedType()
		if objectType == nil {
			objectType = types.Any
		}

		// For...in loops always yield property names as strings
		// This is true for objects, arrays, and other enumerable types
		elementType := types.String

		// Validate that the object type is enumerable
		// In JavaScript/TypeScript, most object types are enumerable
		if bad, shown := c.forInRightHandSideInvalid(objectType); bad {
			c.addErrorWithCode(node.Object, errors.TS2407, fmt.Sprintf("The right-hand side of a 'for...in' statement must be of type 'any', an object type or a type parameter, but here has type '%s'.", shown.String()))
		}

		// Handle the variable declaration/assignment
		if node.Variable != nil {
			if letStmt, ok := node.Variable.(*parser.LetStatement); ok {
				// Define the loop variable with string type (property names)
				if letStmt.Name != nil {
					c.env.Define(letStmt.Name.Value, elementType, false)
					letStmt.ComputedType = elementType
					letStmt.Name.SetComputedType(elementType)
				}
			} else if varStmt, ok := node.Variable.(*parser.VarStatement); ok {
				// Var in for-in header hoists to nearest function/global scope -
				// which is what the comment always said, but originalEnv is only
				// the immediately enclosing scope, not necessarily a function
				// scope.
				if varStmt.Name != nil {
					c.typeLoopVar(varStmt.Name.Value, elementType)
					varStmt.ComputedType = elementType
					varStmt.Name.SetComputedType(elementType)
				}
			} else if arrayDestr, ok := node.Variable.(*parser.ArrayDestructuringDeclaration); ok {
				// Array destructuring: for(const [x, y] in obj)
				c.checkArrayDestructuringInForLoop(arrayDestr, elementType)
			} else if objDestr, ok := node.Variable.(*parser.ObjectDestructuringDeclaration); ok {
				// Object destructuring: for(const {x, y} in obj)
				c.checkObjectDestructuringInForLoop(objDestr, elementType)
			} else if constStmt, ok := node.Variable.(*parser.ConstStatement); ok {
				// Define the loop variable with string type (property names)
				if constStmt.Name != nil {
					c.env.Define(constStmt.Name.Value, elementType, true) // const = true
					constStmt.ComputedType = elementType
					constStmt.Name.SetComputedType(elementType)
				}
			} else if exprStmt, ok := node.Variable.(*parser.ExpressionStatement); ok {
				// This is an existing variable being assigned to
				if exprStmt.Expression != nil {
					if ident, ok := exprStmt.Expression.(*parser.Identifier); ok {
						// Check if the variable exists and is assignable to string
						varType, _, exists := c.env.Resolve(ident.Value)
						if !exists {
							// An undeclared target is an unresolved name, as in
							// a for-of head (tsc's checkIdentifier).
							c.reportUnresolvedOrTDZ(ident)
						} else if !c.rel.IsAssignable(elementType, varType) && !c.forInKeysAssignable(objectType, varType) {
							c.addErrorWithCode(ident, "TS2405", "The left-hand side of a 'for...in' statement must be of type 'string' or 'any'.")
						}
						ident.SetComputedType(elementType)
					} else if c.tscCompat {
						c.checkForInExpressionTarget(exprStmt.Expression, elementType)
					}
				}
			}
		}

		// Visit the body
		if node.Body != nil {
			c.loopDepth++
			c.visit(node.Body)
			c.loopDepth--
		}
	} else {
		c.addError(node, "for...in statement missing object expression")
	}

	// Restore the outer environment
	c.env = originalEnv
	debugPrintf("// [Checker ForInStmt] Restored outer scope %p (from %p)\n", originalEnv, loopEnv)
}

// forInRightHandSideInvalid is tsc's checkForInStatement rule: once null and
// undefined are removed (getNonNullableTypeIfNeeded), the object of a for-in
// must be any, a type parameter or assignable to object. It also returns the
// type the diagnostic shows.
func (c *Checker) forInRightHandSideInvalid(t types.Type) (bool, types.Type) {
	if t == nil {
		return false, nil
	}
	if c.strictNullChecks {
		switch t {
		case types.Null, types.Undefined:
			t = types.Never
		default:
			if u, ok := t.(*types.UnionType); ok {
				var kept []types.Type
				for _, m := range u.Types {
					if m != types.Null && m != types.Undefined {
						kept = append(kept, m)
					}
				}
				if len(kept) != len(u.Types) {
					t = types.NewUnionType(kept...)
				}
			}
		}
	} else if t == types.Null || t == types.Undefined {
		return false, nil // assignable to object without strictNullChecks
	}
	switch tt := t.(type) {
	case *types.TypeParameterType:
		return false, nil
	case *types.EnumMemberType:
		return true, t
	case *types.Primitive:
		switch tt {
		case types.Any:
			return false, nil
		case types.Never, types.Unknown:
			return true, t
		}
	case *types.UnionType:
		for _, m := range tt.Types {
			if m == types.Any {
				return false, nil // the union is any
			}
		}
		for _, m := range tt.Types {
			if _, isEnumMember := m.(*types.EnumMemberType); isEnumMember {
				return true, t
			}
		}
	}
	return !c.rel.IsAssignable(t, types.NonPrimitive), t
}

// extractConstantPropertyName tries to extract a constant property name from a computed property expression
func (c *Checker) extractConstantPropertyName(expr parser.Expression) string {
	switch e := expr.(type) {
	case *parser.StringLiteral:
		return e.Value
	case *parser.NumberLiteral:
		return jsNumberKey(e.Value)
	case *parser.Identifier:
		// For now, we can't resolve identifiers to their constant values during interface checking
		// TODO: Add constant folding support
		return ""
	default:
		// A well-known symbol (`[Symbol.iterator]`) names a member too.
		if key, ok := wellKnownSymbolKey(expr); ok {
			return key
		}
		return ""
	}
}

// computedKeyIsSymbol reports whether a computed member name that names no
// constant property is a unique symbol (`[sym]` with `declare const sym:
// unique symbol`, `[EventEmitter.captureRejectionSymbol]`). The member may be
// declared before its key is typed; tsc requires such a key to have a literal
// or unique symbol type, so an entity name not declared as a literal const or
// an enum member is taken to be a symbol.
func (c *Checker) computedKeyIsSymbol(expr parser.Expression) bool {
	if expr == nil {
		return false
	}
	if t := expr.GetComputedType(); t != nil {
		return t == types.Symbol
	}
	var root *parser.Identifier
	switch e := expr.(type) {
	case *parser.Identifier:
		if t, _, ok := c.env.Resolve(e.Value); ok && t != nil {
			return t == types.Symbol
		}
		root = e
	case *parser.MemberExpression:
		for obj := e.Object; root == nil; {
			switch o := obj.(type) {
			case *parser.Identifier:
				root = o
			case *parser.MemberExpression:
				obj = o.Object
			default:
				return false
			}
		}
	default:
		return false
	}
	if c.program == nil {
		return true
	}
	_, isMember := expr.(*parser.MemberExpression)
	for _, st := range c.program.Statements {
		switch d := st.(type) {
		case *parser.EnumDeclaration:
			if isMember && d.Name != nil && d.Name.Value == root.Value {
				return false
			}
		case *parser.ConstStatement:
			if isMember {
				continue
			}
			for _, decl := range d.Declarations {
				if decl == nil || decl.Name == nil || decl.Name.Value != root.Value {
					continue
				}
				switch decl.Value.(type) {
				case *parser.StringLiteral, *parser.NumberLiteral, *parser.TemplateLiteral, *parser.PrefixExpression:
					return false
				}
			}
		}
	}
	return true
}

// checkWithStatement performs type checking for 'with' statements
func (c *Checker) checkWithStatement(node *parser.WithStatement) {
	if node == nil {
		return
	}
	// tsc does not model `with` scoping and says so, unless the file already
	// has parse errors. Paserati does model it, so this is tsc-mode only.
	if c.tscCompat && (c.program == nil || !c.program.HasParseDiagnostics) {
		c.addErrorWithCode(node, "TS2410", "The 'with' statement is not supported. All symbols in a 'with' block will have type 'any'.")
	}

	// Check the expression (object to extend scope with)
	var withObj WithObject
	if node.Expression != nil {
		c.visit(node.Expression)

		// The expression should be an object type for proper 'with' semantics
		exprType := node.Expression.GetComputedType()
		if exprType == nil {
			exprType = types.Any
		}

		// Create with object and extract known properties
		properties := c.extractPropertiesFromType(exprType)
		withObj = WithObject{
			ExprType:   exprType,
			Properties: properties,
		}

		if checkerDebug {
			debugPrintf("// [Checker WithStmt] Expression type: %s, extracted %d properties\n", exprType.String(), len(properties))
		}
		for propName, propType := range properties {
			if checkerDebug {
				debugPrintf("// [Checker WithStmt] Property '%s': %s\n", propName, propType.String())
			}
		}

		// Push the with object onto the environment stack
		c.env.PushWithObject(withObj)
	}

	// tsc does not check a with body: every name in it may come from the
	// object, so it reports TS2410 (above) instead. Paserati runs with
	// statements, so only the tsc-compatible mode does that; the body is still
	// visited for its types, with its diagnostics discarded.
	if node.Body != nil {
		if c.tscCompat {
			c.speculate(func() { c.visit(node.Body) })
		} else {
			c.visit(node.Body)
		}
	}

	// Pop the with object when done
	if node.Expression != nil {
		c.env.PopWithObject()
	}
}

// extractPropertiesFromType extracts known properties from a type for with statement scope resolution
func (c *Checker) extractPropertiesFromType(typ types.Type) map[string]types.Type {
	properties := make(map[string]types.Type)

	if typ == nil {
		return properties
	}

	switch t := typ.(type) {
	case *types.ObjectType:
		// Copy all properties from the object type
		for propName, propType := range t.Props() {
			properties[propName] = propType
		}
	case *types.Primitive:
		// For 'any' type, we can't know properties at compile time
		if t == types.Any {
			// The compiler will need to emit property access for all unresolved identifiers
			// Return empty map - properties will be resolved at runtime
		}
	default:
		// For other types (primitives, etc.), no known properties
		// In JavaScript, you can use 'with' on any object, but primitives
		// don't have enumerable own properties
	}

	return properties
}

// recordGenericInterfaceDecl remembers where each declaration of a generic
// interface names it, for TS2428 (which tsc reports on every declaration).
func (c *Checker) recordGenericInterfaceDecl(g *types.GenericType, node *parser.InterfaceDeclaration) {
	if c.genericInterfaceDecls == nil {
		c.genericInterfaceDecls = make(map[*types.GenericType][]*parser.Identifier)
	}
	c.genericInterfaceDecls[g] = append(c.genericInterfaceDecls[g], node.Name)
}

// reportInterfaceTypeParameterMismatch reports TS2428 on every declaration of
// the interface when one of them declares different type parameters.
func (c *Checker) reportInterfaceTypeParameterMismatch(g *types.GenericType, node *parser.InterfaceDeclaration) {
	msg := fmt.Sprintf("All declarations of '%s' must have identical type parameters.", node.Name.Value)
	for _, name := range c.genericInterfaceDecls[g] {
		c.addErrorWithCode(name, "TS2428", msg)
	}
	c.addErrorWithCode(node.Name, "TS2428", msg)
}

// caseComparisonDecidable reports whether TS2678 can be judged from the two
// types alone: type parameters and intersections need the constraint-aware
// comparability relation, which typesHaveOverlap does not model.
func (c *Checker) caseComparisonDecidable(switchType, caseType types.Type) bool {
	// never is comparable to everything (it is assignable to every type), so
	// switching on an impossible `string & number` reports no case.
	if switchType == types.Never || caseType == types.Never {
		return false
	}
	for _, t := range []types.Type{switchType, caseType} {
		if c.typeContainsTypeParameter(t) {
			return false
		}
		if hasIntersection(t) {
			return false
		}
	}
	return true
}

func hasIntersection(t types.Type) bool {
	switch tt := t.(type) {
	case *types.IntersectionType:
		return true
	case *types.UnionType:
		for _, m := range tt.Types {
			if hasIntersection(m) {
				return true
			}
		}
	}
	return false
}

// nameGenericType makes obj print as `Name<T, U>` with its own type
// parameters; substitution maps the arguments, so an instantiation prints as
// `Name<string, number>`.
func nameGenericType(obj *types.ObjectType, name string, typeParams []*types.TypeParameter) {
	if obj.GenericName != "" || obj.DisplayName != "" {
		return
	}
	obj.GenericName = name
	for _, tp := range typeParams {
		obj.GenericArgs = append(obj.GenericArgs, &types.TypeParameterType{Parameter: tp})
	}
}

// forEachEffectiveMember calls fn with each member obj has, its own and
// inherited, and the object declaring it: inherited first, so an override
// comes after the member it overrides. An interface extending a class gets
// the class's base members too (undici's Response extends BodyMixin, which
// declares body).
func forEachEffectiveMember(obj *types.ObjectType, fn func(owner *types.ObjectType, name string)) {
	seen := map[*types.ObjectType]bool{}
	var walk func(o *types.ObjectType)
	walk = func(o *types.ObjectType) {
		if seen[o] {
			return
		}
		seen[o] = true
		for _, base := range o.Bases() {
			if inst, ok := base.(*types.InstantiatedType); ok {
				base = inst.Substitute()
			}
			if b, ok := base.(*types.ObjectType); ok {
				walk(b)
			}
		}
		for _, name := range o.PropertyNames() {
			fn(o, name)
		}
	}
	walk(obj)
}

// checkForOfAssignmentPattern checks a for-of head that assigns to an array
// or object pattern of existing references (tsc's checkDestructuringAssignment):
// each target takes its part of the element type, and a default is
// assigned to the target first. Both are reported at the target.
func (c *Checker) checkForOfAssignmentPattern(pattern parser.Expression, sourceType types.Type) {
	assign := func(target, def parser.Expression, partType types.Type) {
		if target == nil {
			return
		}
		switch target.(type) {
		case *parser.ArrayLiteral, *parser.ObjectLiteral:
			c.checkForOfAssignmentPattern(target, partType)
			return
		}
		id, ok := target.(*parser.Identifier)
		if !ok {
			c.visit(target)
			return
		}
		declared, _, found := c.env.Resolve(id.Value)
		if !found {
			c.addCannotFindNameError(id, c.env, id.Value)
			return
		}
		id.SetComputedType(declared)
		if def != nil {
			c.visit(def)
			if dt := def.GetComputedType(); dt != nil {
				dt = c.rel.GetWidenedType(dt)
				if !c.isAssignableWithExpansion(dt, declared) {
					c.addErrorWithCode(id, errors.TS2322, fmt.Sprintf("Type '%s' is not assignable to type '%s'.", dt.String(), declared.String()))
					return
				}
			}
			if partType != nil {
				if stripped := types.RemoveNullUndefined(partType); stripped != nil && stripped != types.Never {
					partType = stripped
				}
			}
		}
		if partType != nil && !c.isAssignableWithExpansion(partType, declared) {
			c.addErrorWithCode(id, errors.TS2322, fmt.Sprintf("Type '%s' is not assignable to type '%s'.", partType.String(), declared.String()))
		}
	}
	split := func(e parser.Expression) (parser.Expression, parser.Expression) {
		if a, ok := e.(*parser.AssignmentExpression); ok && a.Operator == "=" {
			return a.Left, a.Value
		}
		return e, nil
	}
	src := c.rel.GetWidenedType(sourceType)
	switch p := pattern.(type) {
	case *parser.ArrayLiteral:
		c.reportNotIterable(p, src)
		for i, el := range p.Elements {
			if el == nil {
				continue
			}
			if _, rest := el.(*parser.SpreadElement); rest {
				continue
			}
			var part types.Type = types.Any
			switch st := src.(type) {
			case *types.TupleType:
				if i < len(st.ElementTypes) {
					part = st.ElementTypes[i]
				} else {
					part = types.Undefined
				}
			case *types.ArrayType:
				part = st.ElementType
			}
			target, def := split(el)
			assign(target, def, part)
		}
	case *parser.ObjectLiteral:
		obj, _ := src.(*types.ObjectType)
		for _, prop := range p.Properties {
			if prop == nil {
				continue
			}
			key, ok := prop.Key.(*parser.Identifier)
			if !ok {
				continue
			}
			var part types.Type = types.Any
			if obj != nil {
				if t, ok := obj.Props()[key.Value]; ok {
					part = t
				}
			}
			target, def := split(prop.Value)
			if target == nil {
				target = key
			}
			assign(target, def, part)
		}
	}
}

// isPropertyTarget reports whether e is a property access (o.p or o[k]).
func isPropertyTarget(e parser.Expression) bool {
	switch e.(type) {
	case *parser.MemberExpression, *parser.IndexExpression:
		return true
	}
	return false
}

// keepClassBaseForAccess keeps a class an interface extends among the
// interface's bases when the class has private or protected members: the
// members are copied, but their accessibility is nominal and is looked up
// through the bases (types.NonPublicMemberOwner).
func (c *Checker) keepClassBaseForAccess(iface, base *types.ObjectType) {
	if base.ClassMeta == nil {
		return
	}
	for _, name := range base.PropertyNames() {
		if _, nonPublic := types.NonPublicMemberOwner(base, name); nonPublic {
			iface.BaseTypes = append(iface.Bases(), base)
			return
		}
	}
}

// minTypeArgumentCount is the number of leading type parameters without a
// default.
func minTypeArgumentCount(params []*types.TypeParameter) int {
	n := 0
	for i, p := range params {
		if p.Default == nil {
			n = i + 1
		}
	}
	return n
}

// allTypeParametersDefaulted reports whether every declared type parameter
// has a default, so the type needs no type arguments.
func allTypeParametersDefaulted(params []*parser.TypeParameter) bool {
	for _, p := range params {
		if p.DefaultType == nil {
			return false
		}
	}
	return true
}

// aliasNamesWrittenType reports whether a type alias's right-hand side, as
// written, produced a fresh union, intersection, mapped or conditional type
// that the alias should name (rather than a reference to another type).
func aliasNamesWrittenType(written parser.Expression, resolved types.Type) bool {
	switch written.(type) {
	case *parser.UnionTypeExpression:
		_, ok := resolved.(*types.UnionType)
		return ok
	case *parser.IntersectionTypeExpression:
		_, ok := resolved.(*types.IntersectionType)
		return ok
	case *parser.MappedTypeExpression:
		_, ok := resolved.(*types.MappedType)
		return ok
	case *parser.ConditionalTypeExpression:
		_, ok := resolved.(*types.ConditionalType)
		return ok
	}
	return false
}

// checkForInExpressionTarget is tsc's checkForInStatement for an initializer
// that is an expression other than a name: a literal pattern is TS2491, a
// target string keys cannot be assigned to TS2405, and anything that is not a
// variable or property access TS2406.
func (c *Checker) checkForInExpressionTarget(expr parser.Expression, keyType types.Type) {
	switch expr.(type) {
	case *parser.ArrayLiteral, *parser.ObjectLiteral, *parser.ArrayDestructuringAssignment, *parser.ObjectDestructuringAssignment:
		c.addErrorWithCode(expr, "TS2491", "The left-hand side of a 'for...in' statement cannot be a destructuring pattern.")
		return
	}
	c.visit(expr)
	t := expr.GetComputedType()
	_, isThis := expr.(*parser.ThisExpression)
	if isThis && c.functionNestingDepth == 0 && c.getCurrentClassName() == "" {
		// A top-level `this` is typeof globalThis.
		c.addErrorWithCode(expr, "TS2405", "The left-hand side of a 'for...in' statement must be of type 'string' or 'any'.")
		return
	}
	if t != nil && !c.rel.IsAssignable(keyType, t) {
		c.addErrorWithCode(expr, "TS2405", "The left-hand side of a 'for...in' statement must be of type 'string' or 'any'.")
		return
	}
	switch expr.(type) {
	case *parser.Identifier, *parser.MemberExpression, *parser.IndexExpression:
		return
	}
	c.addErrorWithCode(expr, "TS2406", "The left-hand side of a 'for...in' statement must be a variable or a property access.")
}

// forInKeysAssignable reports whether the keys a for-in yields fit target:
// tsc relates `keyof obj & string` (getIndexTypeOrString), so `let k: K;
// for (k in obj)` with obj a `{ [P in K]: T }` is fine.
func (c *Checker) forInKeysAssignable(objectType, target types.Type) bool {
	if objectType == types.Any {
		return false
	}
	keys := c.computeKeyofType(objectType)
	if keys == nil || keys == types.Never {
		return false
	}
	return c.rel.IsAssignable(keys, target)
}
