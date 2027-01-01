package checker

import (
	"fmt"
	"slices"
	"sort"
	"strings"

	"github.com/nooga/paserati/pkg/errors"
	"github.com/nooga/paserati/pkg/parser"
	"github.com/nooga/paserati/pkg/types"
)

// isValidRestParameterType checks if a type is valid for a rest parameter.
// Valid types are array types and tuple types (including variadic tuples).
func isValidRestParameterType(t types.Type) bool {
	t = types.GetEffectiveType(t)
	switch tt := t.(type) {
	case *types.ArrayType, *types.TupleType:
		return true
	case *types.TypeParameterType:
		// A type parameter is fine when its constraint is an array/tuple type
		// (e.g. Args extends any[]); an unconstrained one is not.
		if tt.Parameter != nil && tt.Parameter.Constraint != nil {
			return isValidRestParameterType(tt.Parameter.Constraint)
		}
		return false
	case *types.UnionType:
		for _, member := range tt.Types {
			if !isValidRestParameterType(member) {
				return false
			}
		}
		return true
	case *types.IntersectionType:
		for _, member := range tt.Types {
			if isValidRestParameterType(member) {
				return true
			}
		}
		return false
	case *types.Primitive:
		// `any` (and never) are assignable to any array type.
		return tt == types.Any || tt == types.Never
	case *types.LiteralType:
		return false
	case *types.ObjectType:
		// Interfaces extending Array carry no members here, so an empty object
		// type gets the benefit of the doubt; one with members is not an array.
		if len(tt.CallSigs()) != 0 || len(tt.ConstructSigs()) != 0 {
			return false
		}
		if len(tt.Props()) == 0 {
			return true
		}
		// An interface extending Array or ReadonlyArray inherits their members.
		props := tt.Props()
		for _, name := range []string{"length", "concat", "slice", "forEach"} {
			if _, ok := props[name]; !ok {
				return false
			}
		}
		return true
	}
	// Conditional, indexed-access, infer and other deferred types cannot be
	// judged here.
	return true
}

// getAwaitedType implements the checker-side part of TypeScript's async return
// comparison: Promise<T> and promise-like objects contribute their fulfillment
// type, while non-promise values are used as-is.
func (c *Checker) getAwaitedType(t types.Type) types.Type {
	return c.awaitedTypeOr(t, types.Never)
}

// awaitedTypeOr is getAwaitedType with noValue for a thenable whose callback
// takes nothing.
func (c *Checker) awaitedTypeOr(t, noValue types.Type) types.Type {
	if t == nil {
		return types.Any
	}

	t = types.GetEffectiveType(t)

	// Awaited distributes over a union: `T | Promise<T>` awaits to T.
	if u, ok := t.(*types.UnionType); ok {
		members := make([]types.Type, len(u.Types))
		changed := false
		for i, m := range u.Types {
			members[i] = c.awaitedTypeOr(m, noValue)
			changed = changed || members[i] != m
		}
		if changed {
			return types.NewUnionType(members...)
		}
		return t
	}

	// An intersection is awaited through its `then` member, which is the
	// first thenable constituent's (`Promise<T> & { tag }` awaits to T).
	if inter, ok := t.(*types.IntersectionType); ok {
		for _, m := range inter.Types {
			if a := c.awaitedTypeOr(m, noValue); a != types.GetEffectiveType(m) {
				return a
			}
		}
		return t
	}

	if instType, ok := t.(*types.InstantiatedType); ok {
		if instType.Generic != nil && instType.Generic.Name == "Promise" && len(instType.TypeArguments) > 0 {
			return c.awaitedTypeOr(instType.TypeArguments[0], noValue)
		}

		substituted := instType.Substitute()
		if substituted != nil && substituted != t {
			return c.awaitedTypeOr(substituted, noValue)
		}
	}

	if objType, ok := t.(*types.ObjectType); ok {
		if thenProp, hasThen := objType.EffectiveProperty("then"); hasThen {
			// A generic then (`then<TResult1, TResult2>(...)`) is its body.
			if g, isGeneric := thenProp.(*types.GenericType); isGeneric {
				thenProp = g.Body
			}
			if thenFuncType, ok := thenProp.(*types.ObjectType); ok && len(thenFuncType.CallSigs()) > 0 {
				sig := thenFuncType.CallSigs()[0]
				if len(sig.ParameterTypes) > 0 {
					// onfulfilled may be optional: `(value: T) => ... | undefined | null`.
					callback := types.RemoveNullishTypes(sig.ParameterTypes[0])
					if callbackFuncType, ok := callback.(*types.ObjectType); ok && len(callbackFuncType.CallSigs()) > 0 {
						callbackSig := callbackFuncType.CallSigs()[0]
						if len(callbackSig.ParameterTypes) > 0 {
							value := callbackSig.ParameterTypes[0]
							if value == t {
								return value
							}
							// A thenable that fulfils with itself through others
							// (tsc's awaitedTypeStack) has no awaited type.
							if slices.Contains(c.awaitingThenables, t) || len(c.awaitingThenables) > 50 {
								return types.Any
							}
							c.awaitingThenables = append(c.awaitingThenables, t)
							defer func() { c.awaitingThenables = c.awaitingThenables[:len(c.awaitingThenables)-1] }()
							return c.awaitedTypeOr(value, noValue)
						}
						// A callback that takes nothing says there is no value
						// (tsc's getTypeOfFirstParameterOfSignature): awaiting a
						// fastify reply, whose then has `fulfilled: () => void`,
						// gives never.
						if callbackSig.RestParameterType == nil {
							return noValue
						}
					}
				}
			}
		}
	}

	return t
}

// FunctionCheckContext holds the common context for function checking
type FunctionCheckContext struct {
	ThisType                 types.Type              // this of a JavaScript constructor function or prototype method
	FunctionName             string                  // For logging and recursion
	TypeParameters           []*parser.TypeParameter // Generic type parameters (if any)
	Parameters               []*parser.Parameter     // Parameter nodes
	RestParameter            *parser.RestParameter   // Rest parameter node (if any)
	ReturnTypeAnnotation     parser.Expression       // Return type annotation (if any)
	Body                     parser.Node             // Function body (block or expression)
	IsArrow                  bool                    // Whether this is an arrow function
	IsGenerator              bool                    // Whether this is a generator function (function*)
	IsAsync                  bool                    // Whether this is an async function
	AllowSelfReference       bool                    // Whether to allow recursive self-reference
	AllowOverloadCompletion  bool                    // Whether to check for overload completion
	ContextualParameterTypes []types.Type            // Contextual parameter types from expected signature
	ContextualReturnType     types.Type              // Contextual return type (nil for generic inference)
	VoidPromiseContext       bool                    // See voidPromiseContext
	// InferUnderContext: the return expressions are contextually typed by
	// the expected return type but not checked against it, and the return
	// type is inferred from them (tsc does not elaborate a block-bodied or
	// conditional-arm arrow into its returns).
	InferUnderContext bool
	// KeepBodyType: the type inferred under the context is kept even where the
	// contextual one would do.
	KeepBodyType bool
	// MayReturnNever: a body that cannot complete and has no return
	// statement returns never (see inferBodyReturnType).
	MayReturnNever bool
	// ErrorNode is where a diagnostic about the whole function goes (tsc's
	// getErrorSpanForNode): its name, else the function itself. nil for
	// signatures without a body.
	ErrorNode parser.Node
}

// contextualType is the contextual type of the function's i-th parameter, nil
// if it has none. An explicit `this` parameter does not count in the context.
func (ctx *FunctionCheckContext) contextualType(i int) types.Type {
	if ctx.Parameters[i].IsThis {
		return nil
	}
	if ctx.Parameters[0].IsThis {
		i--
	}
	if i < len(ctx.ContextualParameterTypes) {
		return ctx.ContextualParameterTypes[i]
	}
	return nil
}

// resolveFunctionParameters resolves parameter types and creates the parameter environment setup
// Returns: signature, paramTypes, paramNames, restParameterType, restParameterName, typeParamEnv
// checkOptionalBindingParameters reports TS2463 once for each optional
// binding pattern parameter of a function with a body (the parser rewrites
// those parameters and marks them OptionalPattern).
func (c *Checker) checkOptionalBindingParameters(params []*parser.Parameter) {
	for _, param := range params {
		if param == nil || !param.OptionalPattern || c.reportedOptionalPatterns[param] {
			continue
		}
		if c.reportedOptionalPatterns == nil {
			c.reportedOptionalPatterns = map[*parser.Parameter]bool{}
		}
		c.reportedOptionalPatterns[param] = true
		c.addErrorWithCode(param, errors.TS2463, "A binding pattern parameter cannot be optional in an implementation signature.")
	}
}

func (c *Checker) resolveFunctionParameters(ctx *FunctionCheckContext) (*types.Signature, []types.Type, []*parser.Identifier, types.Type, *parser.Identifier, *Environment) {
	memberSignature := c.memberSignature
	c.memberSignature = false
	c.checkOptionalBindingParameters(ctx.Parameters)
	// 1. First, create an environment for type parameters if this is a generic function
	var typeParamEnv *Environment = c.env

	if len(ctx.TypeParameters) > 0 {
		// Create a new environment that includes type parameters
		typeParamEnv = NewEnclosedEnvironment(c.env)

		typeParams := make([]*types.TypeParameter, len(ctx.TypeParameters))
		for i, typeParamNode := range ctx.TypeParameters {
			typeParam := &types.TypeParameter{
				Name:       typeParamNode.Name.Value,
				Const:      typeParamNode.IsConst,
				In:         typeParamNode.IsIn,
				Out:        typeParamNode.IsOut,
				Constraint: types.Any,
				Index:      i,
			}

			if !typeParamEnv.DefineTypeParameter(typeParam.Name, typeParam) {
				c.redeclarationReportedByBinder()
			}

			typeParams[i] = typeParam
			typeParamNode.SetComputedType(&types.TypeParameterType{Parameter: typeParam})
		}

		// Resolve constraints/defaults after every type parameter is in scope.
		// TypeScript permits later parameters in earlier constraints, e.g. <U extends T, T>.
		for i, typeParamNode := range ctx.TypeParameters {
			typeParam := typeParams[i]

			var constraintType types.Type
			if typeParamNode.Constraint != nil {
				originalEnv := c.env
				c.env = typeParamEnv // Use the type param environment for constraint resolution
				constraintType = c.resolveTypeAnnotation(typeParamNode.Constraint)
				c.env = originalEnv
				if constraintType == nil {
					constraintType = types.Any // Default constraint
				}
			} else {
				constraintType = types.Any // Default constraint
			}

			// Resolve default type if present
			var defaultType types.Type
			if typeParamNode.DefaultType != nil {
				originalEnv := c.env
				c.env = typeParamEnv // Use the type param environment for default type resolution
				defaultType = c.resolveTypeAnnotation(typeParamNode.DefaultType)
				c.env = originalEnv

				// Validate that default type satisfies constraint if both are present
				if defaultType != nil && constraintType != types.Any {
					// Special case: if default type is a type parameter, be permissive
					if _, ok := defaultType.(*types.TypeParameterType); ok {
						// For type parameters as defaults, TypeScript allows them if there exists
						// some valid instantiation that would satisfy the constraint.
						// For now, we're permissive and allow all type parameter defaults.
						// TODO: Implement proper constraint satisfaction checking
					} else if !c.satisfiesTypeArgConstraint(defaultType, constraintType)() {
						c.reportTypeParamDefault(typeParamNode.DefaultType, defaultType, constraintType)
					}
				}
			}

			typeParam.SetConstraint(constraintType)
			typeParam.Default = defaultType

			if checkerDebug {
				debugPrintf("// [Checker Function Common] Defined type parameter '%s' with constraint %s\n",
					typeParam.Name, constraintType.String())
			}
		}
	}

	var paramTypes []types.Type
	var paramNames []*parser.Identifier
	var restParameterType types.Type
	var restParameterName *parser.Identifier

	// 2. Resolve regular parameters using the type parameter environment
	scope := c.functionSignatureScope(typeParamEnv, ctx.Parameters, ctx.RestParameter, ctx.ReturnTypeAnnotation)
	late := ctx.Body == nil || memberSignature
	defaults := c.newDefaultScope(typeParamEnv, ctx.Parameters, late)
	for _, param := range ctx.Parameters {
		var paramType types.Type = types.Any
		if param.TypeAnnotation != nil {
			if resolvedParamType := scope.resolve(param.TypeAnnotation); resolvedParamType != nil {
				paramType = resolvedParamType
			}
		} else if defaultedParameter(param) {
			paramType = defaults.typeOf(param)
		}
		paramTypes = append(paramTypes, paramType)
		scope.defineParam(param, paramType)
		defaults.define(param, paramType)

		// For 'this' parameters, include in signature but don't add to paramNames (no variable)
		if param.IsThis {
			paramNames = append(paramNames, nil) // Placeholder to keep indices aligned
		} else {
			paramNames = append(paramNames, param.Name)
		}
		param.ComputedType = paramType
	}

	// 3. Handle rest parameter if present using the type parameter environment
	if ctx.RestParameter != nil {
		var resolvedRestType types.Type
		if ctx.RestParameter.TypeAnnotation != nil {
			resolvedRestType = scope.resolve(ctx.RestParameter.TypeAnnotation)

			// Rest parameter type should be an array or tuple type
			if resolvedRestType != nil {
				if !isValidRestParameterType(resolvedRestType) {
					c.addErrorWithCode(ctx.RestParameter.TypeAnnotation, errors.TS2370, "A rest parameter must be of an array type.")
					resolvedRestType = &types.ArrayType{ElementType: types.Any}
				}
			}
		}

		if resolvedRestType == nil {
			// Default to any[] if no annotation
			resolvedRestType = &types.ArrayType{ElementType: types.Any}
		}

		restParameterType = resolvedRestType
		restParameterName = ctx.RestParameter.Name
		ctx.RestParameter.ComputedType = restParameterType
		scope.defineRest(ctx.RestParameter, restParameterType)
	}

	// 4. Resolve return type annotation using the type parameter environment
	var expectedReturnType types.Type
	if ctx.ReturnTypeAnnotation != nil {
		expectedReturnType = scope.resolve(ctx.ReturnTypeAnnotation)
	}

	// Create preliminary signature
	optionalParams := c.optionalParamFlags(ctx.Parameters, ctx.ContextualParameterTypes != nil)

	signature := &types.Signature{
		TypeParameters:    c.signatureTypeParameters(ctx.TypeParameters),
		ParameterNames:    parameterNameStrings(ctx.Parameters, ctx.RestParameter),
		ParameterTypes:    paramTypes,
		ReturnType:        expectedReturnType,
		OptionalParams:    optionalParams,
		IsVariadic:        ctx.RestParameter != nil,
		RestParameterType: restParameterType,
	}
	dropThisParam(signature, ctx.Parameters)
	if defaults.waiting && (late || c.deferMethodBodies) {
		c.typeDefaultsLater(signature.ParameterTypes, signature.TypeParameters, ctx.Parameters, c.env)
	}

	return signature, paramTypes, paramNames, restParameterType, restParameterName, typeParamEnv
}

// resolveFunctionParametersWithContext resolves parameter types using contextual type information
// This version prioritizes contextual parameter types over explicit annotations for type inference
func (c *Checker) resolveFunctionParametersWithContext(ctx *FunctionCheckContext) (*types.Signature, []types.Type, []*parser.Identifier, types.Type, *parser.Identifier, *Environment) {
	// If no contextual parameter types, fall back to regular resolution
	if len(ctx.ContextualParameterTypes) == 0 {
		sig, paramTypes, paramNames, restType, restName, env := c.resolveFunctionParameters(ctx)
		// A parameterless callback still takes the contextual return type.
		if sig != nil && ctx.ReturnTypeAnnotation == nil && ctx.ContextualReturnType != nil && sig.ReturnType == nil {
			cp := *sig
			cp.ReturnType = ctx.ContextualReturnType
			sig = &cp
		}
		return sig, paramTypes, paramNames, restType, restName, env
	}
	c.checkOptionalBindingParameters(ctx.Parameters)

	// 1. First, create an environment for type parameters if this is a generic function
	var typeParamEnv *Environment = c.env

	if len(ctx.TypeParameters) > 0 {
		// Create a new environment that includes type parameters
		typeParamEnv = NewEnclosedEnvironment(c.env)

		// Define each type parameter in the environment
		for _, typeParamNode := range ctx.TypeParameters {
			// Resolve constraint if present
			var constraintType types.Type
			if typeParamNode.Constraint != nil {
				originalEnv := c.env
				c.env = typeParamEnv // Use the type param environment for constraint resolution
				constraintType = c.resolveTypeAnnotation(typeParamNode.Constraint)
				c.env = originalEnv
				if constraintType == nil {
					constraintType = types.Any // Default constraint
				}
			} else {
				constraintType = types.Any // Default constraint
			}

			// Resolve default type if present
			var defaultType types.Type
			if typeParamNode.DefaultType != nil {
				originalEnv := c.env
				c.env = typeParamEnv // Use the type param environment for default type resolution
				defaultType = c.resolveTypeAnnotation(typeParamNode.DefaultType)
				c.env = originalEnv

				// Validate that default type satisfies constraint if both are present
				if defaultType != nil && constraintType != types.Any && !c.satisfiesTypeArgConstraint(defaultType, constraintType)() {
					c.reportTypeParamDefault(typeParamNode.DefaultType, defaultType, constraintType)
				}
			}

			// Create the type parameter
			typeParam := &types.TypeParameter{
				Name:       typeParamNode.Name.Value,
				Const:      typeParamNode.IsConst,
				In:         typeParamNode.IsIn,
				Out:        typeParamNode.IsOut,
				Constraint: constraintType,
				Default:    defaultType,
			}

			debugPrintf("// [Checker Function Common] Defined type parameter '%s' with constraint any\n", typeParam.Name)
			typeParamEnv.DefineTypeAlias(typeParam.Name, &types.TypeParameterType{Parameter: typeParam})
		}
	}

	// 2. Resolve parameter types, using contextual types when available
	var paramTypes []types.Type
	var paramNames []*parser.Identifier
	var optionalParams []bool
	scope := c.functionSignatureScope(typeParamEnv, ctx.Parameters, ctx.RestParameter, ctx.ReturnTypeAnnotation)
	defaults := c.newDefaultScope(typeParamEnv, ctx.Parameters, false)

	for i, param := range ctx.Parameters {
		paramNames = append(paramNames, param.Name)

		var paramType types.Type

		// Use contextual type if available and no explicit annotation
		if contextual := ctx.contextualType(i); contextual != nil && param.TypeAnnotation == nil {
			paramType = contextual
			if defaultedParameter(param) {
				paramType = defaults.contextualTypeOf(param, contextual)
			}
			if union, ok := paramType.(*types.UnionType); ok && holdsReference(union) {
				// Its members are narrowed one by one.
				paramType = c.settleType(union)
			}
			if checkerDebug {
				debugPrintf("// [Checker FuncContextual] Using contextual type for param '%s': %s\n", param.Name.Value, paramType.String())
			}
		} else if param.TypeAnnotation != nil {
			// Use explicit annotation
			paramType = scope.resolve(param.TypeAnnotation)
			if paramType == nil {
				paramType = types.Any
			}
		} else if defaultedParameter(param) {
			paramType = defaults.typeOf(param)
		} else {
			// No contextual type and no annotation - use any
			paramType = types.Any
		}

		paramTypes = append(paramTypes, paramType)
		scope.defineParam(param, paramType)
		defaults.define(param, paramType)
		optionalParams = append(optionalParams, param.DefaultValue != nil)
		if param.IsThis {
			param.ComputedType = paramType
		}
	}

	// 3. Handle rest parameter
	var restParameterType types.Type
	var restParameterName *parser.Identifier
	if ctx.RestParameter != nil {
		restParameterName = ctx.RestParameter.Name

		if ctx.RestParameter.TypeAnnotation != nil {
			restParameterType = scope.resolve(ctx.RestParameter.TypeAnnotation)
		} else {
			// The contextual types end with the rest parameter's.
			declared := len(ctx.Parameters)
			if declared > 0 && ctx.Parameters[0].IsThis {
				declared--
			}
			if declared < len(ctx.ContextualParameterTypes) {
				restParameterType = ctx.ContextualParameterTypes[declared]
			}
		}
		if restParameterType == nil {
			// Default rest parameter type
			restParameterType = &types.ArrayType{ElementType: types.Any}
		}
		scope.defineRest(ctx.RestParameter, restParameterType)
	}

	// 4. Resolve return type
	var returnType types.Type
	if ctx.ReturnTypeAnnotation != nil {
		returnType = scope.resolve(ctx.ReturnTypeAnnotation)
	} else if ctx.ContextualReturnType != nil {
		// Use contextual return type if provided and no explicit annotation
		returnType = ctx.ContextualReturnType
	}
	if returnType == nil {
		returnType = types.Any // Will be inferred during body checking
	}

	// 5. Create preliminary signature
	signature := &types.Signature{
		ParameterNames:    parameterNameStrings(ctx.Parameters, ctx.RestParameter),
		ParameterTypes:    paramTypes,
		ReturnType:        returnType,
		OptionalParams:    optionalParams,
		IsVariadic:        ctx.RestParameter != nil,
		RestParameterType: restParameterType,
	}
	dropThisParam(signature, ctx.Parameters)

	return signature, paramTypes, paramNames, restParameterType, restParameterName, typeParamEnv
}

// setupFunctionEnvironment creates the function scope and defines parameters
func (c *Checker) setupFunctionEnvironment(ctx *FunctionCheckContext, paramTypes []types.Type, paramNames []*parser.Identifier, restParameterType types.Type, restParameterName *parser.Identifier, preliminarySignature *types.Signature, typeParamEnv *Environment) *Environment {
	debugPrintf("// [Checker Function Common] Creating scope for '%s'. Current Env: %p\n", ctx.FunctionName, c.env)
	originalEnv := c.env
	// Use the type parameter environment as the base for the function body
	// environment. NewFunctionEnvironment, not NewEnclosedEnvironment: this is a
	// function scope, and GetFunctionScope (which is where every `var` binding
	// lands) walks up until it finds one. A block-scoped env here let a `var` in
	// any function body escape to the *enclosing* function or global scope -
	// `function outer(){ function inner(){ var w = 1; } return w; }` resolved w.
	funcEnv := NewFunctionEnvironment(typeParamEnv)
	funcEnv.isClosure = true
	c.env = funcEnv

	// Define regular parameters (skip 'this' parameters which have nil nameNode)
	for i, nameNode := range paramNames {
		if i < len(paramTypes) && nameNode != nil {
			paramType := paramTypes[i]
			if j := slices.IndexFunc(ctx.Parameters, func(p *parser.Parameter) bool { return p.Name == nameNode }); j >= 0 {
				paramType = c.parameterBindingType(ctx.Parameters[j], paramType)
			}
			if !funcEnv.Define(nameNode.Value, paramType, false) {
				c.redeclarationReportedByBinder()
			}
		}
	}

	// Define rest parameter if present
	if restParameterName != nil && restParameterType != nil {
		if !funcEnv.Define(restParameterName.Value, restParameterType, false) {
			c.redeclarationReportedByBinder()
		}
		if checkerDebug {
			debugPrintf("// [Checker Function Common] Defined rest parameter '%s' with type: %s\n", restParameterName.Value, restParameterType.String())
		}
	} else if ctx.RestParameter != nil && ctx.RestParameter.Pattern != nil && restParameterType != nil {
		c.bindRestPattern(ctx.RestParameter, restParameterType, ctx.Body)
	}

	// Define function itself for recursion if allowed and named
	if ctx.AllowSelfReference && ctx.FunctionName != "<anonymous>" {
		tempFuncTypeForRecursion := types.Type(types.NewFunctionType(preliminarySignature))
		if len(originalEnv.GetPendingOverloads(ctx.FunctionName)) > 0 {
			tempFuncTypeForRecursion, _, _ = originalEnv.Resolve(ctx.FunctionName) // its overloads
		}
		if !funcEnv.Define(ctx.FunctionName, tempFuncTypeForRecursion, false) {
			// This might happen if a param has the same name - parser should likely prevent this
			debugPrintf("// [Checker Function Common] WARNING: function name '%s' conflicts with a parameter\n", ctx.FunctionName)
		}
	}

	c.checkParameterDefaults(ctx, paramTypes)

	return originalEnv
}

// restPatternSource names the value a destructured rest parameter takes apart.
// It is not a name a program can write.
const restPatternSource = "...rest"

// bindRestPattern declares the names a destructured rest parameter
// (`...[a, b]: [number, string]`, `...{ length }: T[]`) binds, in the current
// scope of the function with the given body: a declaration of the pattern from a value of the parameter's type, as
// the parser writes the other destructured parameters.
func (c *Checker) bindRestPattern(rest *parser.RestParameter, restType types.Type, body parser.Node) {
	defer func(outer parser.Node) { c.currentBody = outer }(c.currentBody)
	c.currentBody = body
	if arr, ok := restType.(*types.ArrayType); ok && rest.TypeAnnotation == nil && arr.ElementType == types.Any {
		// Neither annotated nor contextually typed: the pattern itself gives
		// the type, with every name any (tsc's getTypeFromBindingPattern).
		restType = types.Any
	}
	c.env.Define(restPatternSource, restType, true)
	source := &parser.Identifier{Token: rest.Token, Value: restPatternSource}
	switch pattern := rest.Pattern.(type) {
	case *parser.ArrayParameterPattern:
		c.visit(&parser.ArrayDestructuringDeclaration{Token: pattern.Token, Elements: pattern.Elements, Value: source})
	case *parser.ObjectParameterPattern:
		c.visit(&parser.ObjectDestructuringDeclaration{Token: pattern.Token, Properties: pattern.Properties, RestProperty: pattern.RestProperty, Value: source})
	}
}

// checkFunctionBody visits the function body and handles return type inference
func (c *Checker) checkFunctionBody(ctx *FunctionCheckContext, expectedReturnType types.Type) types.Type {
	c.validateParamListBasic(ctx.Parameters)
	c.noteImplicitAnyParameters(ctx)

	// Set return context
	outerExpectedReturnType := c.currentExpectedReturnType
	outerInferredReturnTypes := c.currentInferredReturnTypes
	outerInferredYieldTypes := c.currentInferredYieldTypes

	defer c.enterConditionScope(ctx.Parameters, ctx.Body)()
	defer c.enterPredicateSite(ctx.Parameters, ctx.Body, ctx.ReturnTypeAnnotation == nil && !ctx.IsAsync && !ctx.IsGenerator)()

	c.currentExpectedReturnType = expectedReturnType
	c.currentInferredReturnTypes = nil
	outerUnchecked := c.uncheckedReturns
	outerOfParameter := c.returnsOfParameter
	c.uncheckedReturns = ctx.InferUnderContext && expectedReturnType != nil
	defer func() { c.uncheckedReturns, c.returnsOfParameter = outerUnchecked, outerOfParameter }()
	c.returnsOfParameter = c.uncheckedReturns
	if c.uncheckedReturns {
		c.currentInferredReturnTypes = []types.Type{}
	}
	c.currentInferredYieldTypes = []types.Type{} // Always collect yield types for generators
	if expectedReturnType == nil {
		c.currentInferredReturnTypes = []types.Type{}
	}

	// Set async/generator context
	outerInAsyncFunction := c.inAsyncFunction
	outerInGeneratorFunction := c.inGeneratorFunction
	c.inAsyncFunction = ctx.IsAsync
	c.inGeneratorFunction = ctx.IsGenerator
	outerVoidPromise := c.voidPromiseBody
	c.voidPromiseBody = ctx.VoidPromiseContext
	defer func() { c.voidPromiseBody = outerVoidPromise }()
	outerNextTyped := c.generatorNextTyped
	c.generatorNextTyped = ctx.ReturnTypeAnnotation != nil || (ctx.ContextualReturnType != nil && ctx.ContextualReturnType != types.Any) ||
		(expectedReturnType != nil && expectedReturnType != types.Any) || c.argumentGenerators[ctx.Body]
	defer func() { c.generatorNextTyped = outerNextTyped }()

	// Reset loop/switch/label context for new function scope
	outerLoopDepth := c.loopDepth
	outerSwitchDepth := c.switchDepth
	outerActiveLabels := c.activeLabels
	outerCrossTargets := c.crossFunctionTargets
	c.crossFunctionTargets = outerCrossTargets || outerLoopDepth > 0 || outerSwitchDepth > 0 || len(outerActiveLabels) > 0
	c.loopDepth = 0
	c.switchDepth = 0
	c.activeLabels = make(map[string]bool)
	c.functionNestingDepth++
	immediate := c.immediateBodies[ctx.Body]
	if immediate {
		c.immediateFunctions++
	}
	if !ctx.IsArrow {
		c.nonArrowFunctionDepth++
		defer func(outer string) { c.functionName = outer }(c.functionName)
		c.functionName = ctx.FunctionName
	}
	outerInArrow := c.innermostFunctionIsArrow
	c.innermostFunctionIsArrow = ctx.IsArrow

	// Set up 'this' context - check for explicit 'this' parameter
	outerThisType := c.currentThisType
	outerImplicitThis := c.implicitAnyThis
	if !ctx.IsArrow {
		c.implicitAnyThis = false
	}
	hasExplicitThisParam := false
	for _, param := range ctx.Parameters {
		if param.IsThis {
			hasExplicitThisParam = true
			// Use the resolved type from parameter resolution
			if param.ComputedType != nil {
				c.currentThisType = param.ComputedType
				if checkerDebug {
					debugPrintf("// [Checker Function Body] Using explicit this parameter type: %s\n", param.ComputedType.String())
				}
			} else {
				c.currentThisType = types.Any
			}
			break
		}
	}

	if !hasExplicitThisParam && ctx.ThisType != nil && !ctx.IsArrow {
		c.currentThisType = ctx.ThisType
	} else if !hasExplicitThisParam {
		// No explicit 'this' parameter - only set to 'any' if not already set by calling context
		// (an arrow at the top level keeps the file's `this`).
		if c.currentThisType == nil && !ctx.IsArrow {
			c.currentThisType = types.Any
			// A function with no this of its own: reading it is TS2683.
			c.implicitAnyThis = !ctx.IsArrow && !c.hasContextualThis(ctx.Body)
			debugPrintf("// [Checker Function Body] No explicit this parameter and no context, setting this to any for function literal\n")
		} else {
			if checkerDebug {
				debugPrintf("// [Checker Function Body] No explicit this parameter, but context already set this to: %s\n", c.currentThisType.String())
			}
		}
	}

	var finalReturnType types.Type

	// Visit body
	c.hoistFunctionBodyVars(ctx.Body)
	selfName := ctx.FunctionName
	if !ctx.AllowSelfReference {
		selfName = ""
	}
	defer c.enterSelfCalls(selfName, ctx.Parameters, ctx.Body, ctx.IsAsync)()
	if exprBody, ok := ctx.Body.(parser.Expression); ok && ctx.IsArrow && expectedReturnType != nil {
		// An expression body is contextually typed by the return type, like a
		// return statement's value: `(n): [number, number] => [n, n]`.
		contextType := expectedReturnType
		if ctx.IsAsync {
			contextType = c.asyncReturnContext(exprBody, contextType)
		}
		c.visitWithContext(exprBody, &ContextualType{ExpectedType: contextType, OfParameter: c.returnsOfParameter})
	} else if exprBody, ok := ctx.Body.(parser.Expression); ok && ctx.IsArrow && c.returnsVoidPromise(exprBody) {
		c.visitWithContext(exprBody, &ContextualType{ExpectedType: voidOrPromise()})
	} else {
		c.visitFunctionBody(ctx.Body)
	}
	if exprBody, ok := ctx.Body.(parser.Expression); ok {
		c.notePredicate(exprBody)
	}
	if block, ok := ctx.Body.(*parser.BlockStatement); ok && !c.uncheckedReturns {
		c.checkMissingReturn(ctx.ReturnTypeAnnotation, expectedReturnType, block, ctx.IsAsync, ctx.IsGenerator)
	}
	if c.uncheckedReturns {
		var inferred types.Type
		if exprBody, ok := ctx.Body.(parser.Expression); ok {
			inferred = c.memberLiteral(exprBody, exprBody.GetComputedType())
		} else {
			inferred = c.inferBodyReturnType(ctx, nil)
		}
		if inferred == nil {
			inferred = types.Any
		}
		if ctx.IsAsync && !ctx.IsGenerator {
			inferred = c.getAwaitedType(inferred)
			if _, undefined, _ := nullishFacts(expectedReturnType); undefined && inferred == types.Void {
				inferred = types.Undefined
			}
		}
		// The inferred type stands in for the contextual one when it fits,
		// unless it is any or the context still names type parameters being
		// inferred: then the body's own type is what inference needs.
		if c.immediateBodies[ctx.Body] && isLiteralTypeForReport(inferred) {
			// A function called where it is written has no contextual
			// signature, so a literal it returns widens all the same.
			inferred = c.rel.GetWidenedType(inferred)
		} else if lit, ok := inferred.(*types.LiteralType); ok && ctx.KeepBodyType {
			if inferred = c.keepContextLiterals(lit, expectedReturnType, 0); !inferred.(*types.LiteralType).Regular && !literalKeptByContext(lit, expectedReturnType) {
				inferred = c.rel.GetWidenedType(lit)
			}
		} else if !ctx.KeepBodyType && inferred != types.Any && !c.typeContainsTypeParameter(expectedReturnType) && !mentionsParameter(expectedReturnType) && c.rel.IsAssignable(inferred, expectedReturnType) {
			inferred = regularLiteral(c.returnedPart(expectedReturnType, inferred))
		}
		finalReturnType = inferred
	}

	// Handle different body types
	if c.uncheckedReturns {
		// Inferred above.
	} else if ctx.IsArrow {
		// Special handling for arrow function expression bodies
		if exprBody, ok := ctx.Body.(parser.Expression); ok {
			bodyType := c.memberLiteral(exprBody, exprBody.GetComputedType())
			if bodyType == nil {
				bodyType = types.Any
			}

			// For expression bodies, the body type is the return type
			if c.currentInferredReturnTypes != nil {
				c.currentInferredReturnTypes = append(c.currentInferredReturnTypes, bodyType)
			}

			// Check expression body type against annotation
			if expectedReturnType != nil {
				sourceType := bodyType
				targetType := expectedReturnType
				if ctx.IsAsync {
					sourceType = c.getAwaitedType(sourceType)
					targetType = c.getAwaitedType(targetType)
				}
				if _, ok := targetType.(*types.TypePredicateType); ok {
					targetType = types.Boolean
				}
				bodyExpr := exprBody
				// A parameterless callback only contextually typed here keeps
				// the type of a body that does not fit: relating it to the
				// parameter then reports (and elaborates) the mismatch, as tsc
				// does (`foo(() => g)` is "did you mean to call").
				deferToCaller := ctx.ReturnTypeAnnotation == nil && ctx.ContextualReturnType != nil &&
					len(ctx.ContextualParameterTypes) == 0 && len(ctx.Parameters) == 0 && ctx.RestParameter == nil
				if deferToCaller && !c.assignableToFresh(bodyExpr, sourceType, targetType) {
					finalReturnType = bodyType
				} else {
					fits := true
					if bodyExpr != nil && !c.assignableToFresh(bodyExpr, sourceType, targetType) {
						c.reportNotAssignable(exprBody, bodyExpr, sourceType, targetType, headAssign)
						fits = false
					} else if bodyExpr == nil && !c.isAssignableWithExpansion(sourceType, targetType) {
						c.reportNotAssignable(exprBody, nil, sourceType, targetType, headAssign)
						fits = false
					}
					finalReturnType = expectedReturnType
					if ctx.ReturnTypeAnnotation == nil && fits && !ctx.IsAsync {
						// Unannotated, the arrow returns its body's type: the
						// contextual type only typed the body (tsc's
						// getReturnTypeFromBody), and widens a literal it
						// does not ask for.
						bodyType = c.keepContextLiterals(bodyType, expectedReturnType, 0)
						finalReturnType = bodyType
						if lit, ok := bodyType.(*types.LiteralType); ok && !lit.Regular && !literalKeptByContext(lit, expectedReturnType) {
							finalReturnType = c.rel.GetWidenedType(lit)
						}
					}
				}
			} else {
				finalReturnType = c.widenedUnit(bodyType)
			}
		} else {
			// Block body for arrow function - use normal inference
			finalReturnType = c.inferBodyReturnType(ctx, expectedReturnType)
		}
	} else {
		// Regular function - use normal inference
		finalReturnType = c.inferBodyReturnType(ctx, expectedReturnType)
	}

	if block, ok := ctx.Body.(*parser.BlockStatement); ok && !c.uncheckedReturns {
		var inferred types.Type
		if ctx.ReturnTypeAnnotation == nil {
			inferred = finalReturnType
		}
		c.checkImplicitReturns(ctx.ErrorNode, ctx.ReturnTypeAnnotation, expectedReturnType, inferred, block, ctx.IsAsync, ctx.IsGenerator)
	}

	// Restore return context, this context, and async/generator context
	c.currentExpectedReturnType = outerExpectedReturnType
	c.currentInferredReturnTypes = outerInferredReturnTypes
	c.bodyYieldTypes = c.currentInferredYieldTypes
	c.currentInferredYieldTypes = outerInferredYieldTypes
	c.currentThisType = outerThisType
	c.implicitAnyThis = outerImplicitThis
	c.inAsyncFunction = outerInAsyncFunction
	c.inGeneratorFunction = outerInGeneratorFunction
	c.loopDepth = outerLoopDepth
	c.crossFunctionTargets = outerCrossTargets
	c.switchDepth = outerSwitchDepth
	c.activeLabels = outerActiveLabels
	c.functionNestingDepth--
	if immediate {
		c.immediateFunctions--
	}
	if !ctx.IsArrow {
		c.nonArrowFunctionDepth--
	}
	c.innermostFunctionIsArrow = outerInArrow

	if ctx.ReturnTypeAnnotation != nil {
		finalReturnType = regularLiteral(finalReturnType)
	} else {
		finalReturnType = c.wideningLiteral(finalReturnType)
	}
	return c.withPredicate(finalReturnType)
}

// inferFinalReturnType handles return type inference logic
// inferBodyReturnType is inferFinalReturnType for ctx's block body: a body
// with no return statement whose end is unreachable returns never when the
// function may (tsc's mayReturnNever: function expressions, arrows and
// object literal methods, not declarations or class methods).
func (c *Checker) inferBodyReturnType(ctx *FunctionCheckContext, expectedReturnType types.Type) types.Type {
	if expectedReturnType == nil && (ctx.MayReturnNever || c.selfCalls.returned) && !ctx.IsGenerator && len(c.currentInferredReturnTypes) == 0 {
		if block, ok := ctx.Body.(*parser.BlockStatement); ok && !c.endReachable(block) {
			return types.Never
		}
	}
	return c.inferFinalReturnType(expectedReturnType, ctx.FunctionName, ctx.Body)
}

func (c *Checker) inferFinalReturnType(expectedReturnType types.Type, functionName string, body parser.Node) types.Type {
	if expectedReturnType != nil {
		return expectedReturnType
	}

	// Infer from collected return types
	if len(c.currentInferredReturnTypes) == 0 {
		return types.Void // Functions with no return statements have void return type
	}

	c.readJoined(c.currentInferredReturnTypes...)
	finalType := c.returnTypeOfReturns(c.currentInferredReturnTypes, body)
	if checkerDebug {
		debugPrintf("// [Checker Function Common] Inferred return type for '%s': %s\n", functionName, finalType.String())
	}
	return finalType
}

// createFinalFunctionType creates the final unified ObjectType for the function
func (c *Checker) createFinalFunctionType(ctx *FunctionCheckContext, paramTypes []types.Type, finalReturnType types.Type, restParameterType types.Type) *types.ObjectType {
	optionalParams := c.optionalParamFlags(ctx.Parameters, ctx.ContextualParameterTypes != nil)

	// Create final signature
	sig := &types.Signature{
		TypeParameters:    c.signatureTypeParameters(ctx.TypeParameters),
		ParameterNames:    parameterNameStrings(ctx.Parameters, ctx.RestParameter),
		ParameterTypes:    paramTypes,
		ReturnType:        finalReturnType,
		OptionalParams:    optionalParams,
		IsVariadic:        ctx.RestParameter != nil,
		RestParameterType: restParameterType,
		WrittenParams:     allParametersAnnotated(ctx.Parameters, ctx.RestParameter),
	}
	dropThisParam(sig, ctx.Parameters)

	// Create unified ObjectType with call signature
	return types.NewFunctionType(sig)
}

func parameterNameStrings(params []*parser.Parameter, rest *parser.RestParameter) []string {
	if len(params) == 0 && rest == nil {
		return nil
	}
	names := make([]string, len(params), len(params)+1)
	for i, param := range params {
		if param != nil && param.SourcePattern != nil {
			names[i] = bindingNameText(param.SourcePattern)
		} else if param != nil && param.Name != nil {
			names[i] = param.Name.Value
		} else if param != nil && param.Pattern != nil {
			names[i] = bindingNameText(param.Pattern)
		}
	}
	// The rest parameter's name follows (types.Signature.ParameterNames).
	if rest != nil && rest.Name != nil {
		names = append(names, rest.Name.Value)
	} else if rest != nil && rest.Pattern != nil {
		names = append(names, bindingNameText(rest.Pattern))
	}
	return names
}

// bindingNameText prints a parameter's binding name as tsc does in a
// signature: a destructuring pattern without its initializers, `{ a, b: c }`
// or `[x, ...y]`.
func bindingNameText(e parser.Expression) string {
	element := func(target parser.Expression, isRest bool) string {
		s := bindingNameText(target)
		if isRest {
			s = "..." + s
		}
		return s
	}
	switch p := e.(type) {
	case nil:
		return ""
	case *parser.Identifier:
		return p.Value
	case *parser.ObjectParameterPattern:
		parts := make([]string, 0, len(p.Properties)+1)
		for _, prop := range p.Properties {
			if prop == nil {
				continue
			}
			key := bindingNameText(prop.Key)
			if k, ok := prop.Key.(*parser.Identifier); ok {
				key = k.Value
			}
			target := bindingNameText(prop.Target)
			if prop.Target == nil || target == key {
				parts = append(parts, key)
			} else {
				parts = append(parts, key+": "+target)
			}
		}
		if p.RestProperty != nil {
			parts = append(parts, element(p.RestProperty.Target, true))
		}
		if len(parts) == 0 {
			return "{}"
		}
		return "{ " + strings.Join(parts, ", ") + " }"
	case *parser.ArrayParameterPattern:
		parts := make([]string, 0, len(p.Elements))
		for _, el := range p.Elements {
			if el == nil {
				parts = append(parts, "")
				continue
			}
			parts = append(parts, element(el.Target, el.IsRest))
		}
		return "[" + strings.Join(parts, ", ") + "]"
	}
	return e.String()
}

func (c *Checker) signatureTypeParameters(typeParamNodes []*parser.TypeParameter) []*types.TypeParameter {
	if len(typeParamNodes) == 0 {
		return nil
	}
	typeParams := make([]*types.TypeParameter, 0, len(typeParamNodes))
	for _, typeParamNode := range typeParamNodes {
		if computed, ok := typeParamNode.GetComputedType().(*types.TypeParameterType); ok && computed.Parameter != nil {
			typeParams = append(typeParams, computed.Parameter)
		}
	}
	return typeParams
}

// dropThisParam removes an explicit `this` parameter from a signature. It
// constrains the receiver, not the arguments, so it takes no part in call
// arity or assignability.
func dropThisParam(sig *types.Signature, params []*parser.Parameter) {
	if len(params) == 0 || params[0] == nil || !params[0].IsThis || len(sig.ParameterTypes) == 0 {
		return
	}
	sig.ThisType = sig.ParameterTypes[0]
	sig.ParameterTypes = sig.ParameterTypes[1:]
	if len(sig.ParameterNames) > 0 {
		sig.ParameterNames = sig.ParameterNames[1:]
	}
	if len(sig.OptionalParams) > 0 {
		sig.OptionalParams = sig.OptionalParams[1:]
	}
}

// implicitAnyParam is a parameter that so far has no written, initial or
// contextual type.
type implicitAnyParam struct {
	name *parser.Identifier
	rest bool
	// array is set if its default makes it an any[].
	array bool
}

// noteImplicitAnyParameters records the parameters of a function being checked
// that have no written type, no initializer with a type and no contextual type
// (noImplicitAny). A function may be checked more than once, first without and
// then with a contextual signature, so the report waits for the end of the
// program (reportImplicitAnyParameters) and a contextual visit withdraws it.
func (c *Checker) noteImplicitAnyParameters(ctx *FunctionCheckContext) {
	if !c.noImplicitAny {
		return
	}
	if c.implicitAnyParams == nil {
		c.implicitAnyParams = make(map[parser.Node]implicitAnyParam)
	}
	for i, param := range ctx.Parameters {
		if param == nil || param.IsThis || param.Name == nil || param.TypeAnnotation != nil ||
			param.Pattern != nil || param.IsDestructuring || strings.HasPrefix(param.Name.Value, "__destructured_param_") {
			continue
		}
		implicit, array := c.defaultIsImplicitAny(param)
		if !implicit {
			continue
		}
		if (i < len(ctx.ContextualParameterTypes) && ctx.ContextualParameterTypes[i] != nil) || c.contextualParams[param] {
			delete(c.implicitAnyParams, param)
			continue
		}
		c.implicitAnyParams[param] = implicitAnyParam{name: param.Name, array: array}
	}
	if rest := ctx.RestParameter; rest != nil && rest.Name != nil && rest.TypeAnnotation == nil {
		if len(ctx.ContextualParameterTypes) > len(ctx.Parameters) || c.contextualParams[rest] {
			delete(c.implicitAnyParams, rest)
		} else {
			c.implicitAnyParams[rest] = implicitAnyParam{name: rest.Name, rest: true}
		}
	}
}

// reportImplicitAnyParameters reports TS7006 / TS7019 for every parameter
// still without a type once the whole program has been checked.
func (c *Checker) reportImplicitAnyParameters() {
	pending := make([]implicitAnyParam, 0, len(c.implicitAnyParams))
	for _, p := range c.implicitAnyParams {
		pending = append(pending, p)
	}
	sort.Slice(pending, func(i, j int) bool {
		return parser.GetTokenFromNode(pending[i].name).StartPos < parser.GetTokenFromNode(pending[j].name).StartPos
	})
	for _, p := range pending {
		if p.rest {
			c.addErrorWithCode(p.name, errors.TS7019, fmt.Sprintf("Rest parameter '%s' implicitly has an 'any[]' type.", p.name.Value))
		} else if p.array {
			c.addErrorWithCode(p.name, errors.TS7006, fmt.Sprintf("Parameter '%s' implicitly has an 'any[]' type.", p.name.Value))
		} else {
			c.addErrorWithCode(p.name, errors.TS7006, fmt.Sprintf("Parameter '%s' implicitly has an 'any' type.", p.name.Value))
		}
	}
	c.implicitAnyParams = nil
}

// hasContextualThis reports whether the function with the given body gets
// its this from where it is written, as tsc's getContextualThisParameterType
// does: a method or property value of an object literal (this is the
// literal) and the value assigned to `obj.x` or `obj[x]` (this is obj).
func (c *Checker) hasContextualThis(body parser.Node) bool {
	if c.program == nil || isNilNode(body) {
		return false
	}
	if c.contextualThisBodies == nil || c.contextualThisProgram != c.program {
		c.contextualThisProgram = c.program
		c.contextualThisBodies = map[parser.Node]bool{}
		mark := func(fn parser.Expression) {
			switch f := fn.(type) {
			case *parser.FunctionLiteral:
				if f.Body != nil {
					c.contextualThisBodies[f.Body] = true
				}
			case *parser.ShorthandMethod:
				if f.Body != nil {
					c.contextualThisBodies[f.Body] = true
				}
			case *parser.MethodDefinition:
				if f.Value != nil && f.Value.Body != nil {
					c.contextualThisBodies[f.Value.Body] = true
				}
			}
		}
		forEachDescendant(c.program, func(n parser.Node) {
			switch e := n.(type) {
			case *parser.ObjectLiteral:
				for _, p := range e.Properties {
					if p != nil {
						mark(p.Value)
					}
				}
			case *parser.ShorthandMethod:
				mark(e)
			case *parser.CallExpression:
				// FIXME: a function literal argument may get its this from
				// the callee's parameter type (a listener's `this: Target`),
				// which is not modelled here; stay quiet for method calls.
				if _, isMember := e.Function.(*parser.MemberExpression); isMember {
					for _, a := range e.Arguments {
						mark(a)
					}
				}
			case *parser.AssignmentExpression:
				switch e.Left.(type) {
				case *parser.MemberExpression, *parser.IndexExpression:
					mark(e.Value)
				}
			}
		})
	}
	return c.contextualThisBodies[body]
}

// returnTypeOfReturns is the type the returns of a function body make: bare
// `return;` statements (recorded as void) make it void, or contribute
// undefined beside returns with values, as in tsc.
func (c *Checker) returnTypeOfReturns(returned []types.Type, body parser.Node) types.Type {
	allVoid := true
	for _, t := range returned {
		if t != types.Void {
			allVoid = false
			break
		}
	}
	if allVoid {
		return types.Void
	}
	// never[] (a returned `[]`) is a subtype of every other returned array:
	// tsc's subtype reduction leaves `string[]` of string[] | never[].
	hasArray := slices.ContainsFunc(returned, func(t types.Type) bool {
		switch t := t.(type) {
		case *types.ArrayType:
			return t.ElementType != types.Never
		case *types.TupleType:
			return true
		}
		return false
	})
	normalized := make([]types.Type, 0, len(returned))
	for _, t := range returned {
		if t == types.Void {
			t = types.Undefined
		}
		if arr, ok := t.(*types.ArrayType); ok && hasArray && arr.ElementType == types.Never {
			continue
		}
		normalized = append(normalized, t)
	}
	if block, ok := body.(*parser.BlockStatement); ok && c.strictNullChecks && !slices.ContainsFunc(normalized, func(t types.Type) bool { return t == types.Undefined || c.isJSInstance(t) }) && c.endReachable(block) {
		normalized = append(normalized, types.Undefined) // it may end without a return
	}
	return c.widenedUnit(types.NewUnionType(c.withoutBasedLiterals(normalized)...))
}

// allParametersAnnotated reports whether every parameter of a function has a
// type annotation, so that tsc prints a function expression's parameters as
// written (see types.Signature.WrittenParams).
func allParametersAnnotated(params []*parser.Parameter, rest *parser.RestParameter) bool {
	for _, p := range params {
		if p == nil || p.TypeAnnotation == nil {
			return false
		}
	}
	return rest == nil || rest.TypeAnnotation != nil
}

// parameterBindingType is the type a parameter has inside its function: an
// optional one (`p?: T`) may be undefined there, and one with a default
// (`p: T | undefined = d`) is not, unless the default may be.
func (c *Checker) parameterBindingType(p *parser.Parameter, t types.Type) types.Type {
	if p.DefaultValue != nil && p.Name != nil && c.strictNullChecks && t != nil {
		if union, ok := t.(*types.UnionType); ok && slices.Contains(union.Types, types.Type(types.Undefined)) && !c.defaultMayBeUndefined(p, t) {
			c.env.assignable(p.Name.Value, t)
			return removeUndefinedMember(t)
		}
		return t
	}
	if !p.Optional || p.DefaultValue != nil || !c.strictNullChecks || t == nil || t == types.Any || t == types.Unknown {
		return t
	}
	return types.NewUnionType(t, types.Undefined)
}

// defaultMayBeUndefined reports whether the default of a parameter declared t
// can be undefined itself.
func (c *Checker) defaultMayBeUndefined(p *parser.Parameter, t types.Type) bool {
	switch p.DefaultValue.(type) {
	case *parser.StringLiteral, *parser.NumberLiteral, *parser.BooleanLiteral, *parser.TemplateLiteral, *parser.NullLiteral,
		*parser.ObjectLiteral, *parser.ArrayLiteral, *parser.ArrowFunctionLiteral, *parser.FunctionLiteral, *parser.NewExpression:
		return false
	}
	var given types.Type
	c.speculate(func() {
		c.visitWithContext(p.DefaultValue, &ContextualType{ExpectedType: t, IsContextual: true})
		given = p.DefaultValue.GetComputedType()
	})
	if union, ok := given.(*types.UnionType); ok {
		return slices.Contains(union.Types, types.Type(types.Undefined))
	}
	return given == types.Undefined
}
