package checker

import (
	"fmt"
	"github.com/nooga/paserati/pkg/errors"
	"maps"
	"slices"

	"github.com/nooga/paserati/pkg/parser"
	"github.com/nooga/paserati/pkg/types"
	"github.com/nooga/paserati/pkg/vm"
)

// iifeParameters returns the parameters of a function or arrow literal that
// is called directly (an IIFE), or nil.
func iifeParameters(callee parser.Expression) []*parser.Parameter {
	switch fn := callee.(type) {
	case *parser.FunctionLiteral:
		return fn.Parameters
	case *parser.ArrowFunctionLiteral:
		return fn.Parameters
	}
	return nil
}

// iifeSignature makes the untyped parameters of an immediately invoked
// function optional when it has more parameters than the call has arguments,
// counted as written (tsc's getSignatureFromDeclaration).
func iifeSignature(callee parser.Expression, sig *types.Signature, argCount int) *types.Signature {
	params := iifeParameters(callee)
	if len(params) != len(sig.ParameterTypes) {
		return sig
	}
	count := len(params)
	if sig.IsVariadic || sig.RestParameterType != nil {
		count++
	}
	if count <= argCount {
		return sig
	}
	cp := *sig
	cp.OptionalParams = make([]bool, len(params))
	for i, p := range params {
		cp.OptionalParams[i] = p.TypeAnnotation == nil || i < len(sig.OptionalParams) && sig.OptionalParams[i]
	}
	return &cp
}

// formatArityError renders a TypeScript-style TS2554 "Expected N arguments,
// but got M." message. When min < max (some trailing parameters are
// optional), the expected count is rendered as a "min-max" range, matching
// how TypeScript reports arity errors for signatures with optional
// parameters (e.g. "Expected 1-2 arguments, but got 0.").
func formatArityError(min, max, actual int) string {
	if min < max {
		return fmt.Sprintf("Expected %d-%d arguments, but got %d.", min, max, actual)
	}
	return fmt.Sprintf("Expected %d arguments, but got %d.", min, actual)
}

// calculateEffectiveArgCount is the number of effective arguments (see
// effectiveArguments), or -1 when a spread of unknown length is among them.
func (c *Checker) calculateEffectiveArgCount(arguments []parser.Expression) int {
	if spreadArgumentIndex(arguments) >= 0 {
		return -1
	}
	return len(arguments)
}

// validateSpreadArgument visits the operand of a spread of unknown length and
// reports one that cannot be iterated. Whether the call takes a spread there
// is reportSpreadArity's question.
func (c *Checker) validateSpreadArgument(spreadElement *parser.SpreadElement) bool {
	c.visit(spreadElement.Argument)
	argType := spreadElement.Argument.GetComputedType()
	if argType == nil {
		return false // Error already reported
	}
	if c.isDefinitelyNotIterable(argType) {
		c.reportNotIterable(spreadElement.Argument, argType)
		return false
	}
	return true
}

// checkFixedArgumentsWithSpread checks fixed parameters against arguments,
// properly expanding spread elements
func (c *Checker) checkFixedArgumentsWithSpread(arguments []parser.Expression, paramTypes []types.Type, isVariadicFunction bool, optionalParams ...[]bool) bool {
	// Extract optional params info if provided
	var isOptional []bool
	if len(optionalParams) > 0 {
		isOptional = optionalParams[0]
	}
	allOk := true
	effectiveArgIndex := 0
	visited := c.skipArgContexts
	c.skipArgContexts = nil

	for _, argNode := range arguments {
		if spreadElement, isSpread := argNode.(*parser.SpreadElement); isSpread {
			if !c.validateSpreadArgument(spreadElement) {
				allOk = false
				effectiveArgIndex += 1 // Conservative estimate for error recovery
				continue
			}

			// Handle spread element type checking
			argType := spreadOperandType(spreadElement.Argument.GetComputedType())

			// What is left after effectiveArguments is a spread of unknown
			// length: its element type meets the parameter at the spread
			// (tsc's checkSpreadExpression).
			if effectiveArgIndex < len(paramTypes) {
				elem, paramType := c.getSpreadElementType(argType), paramTypes[effectiveArgIndex]
				if effectiveArgIndex < len(isOptional) && isOptional[effectiveArgIndex] {
					paramType = types.NewUnionType(paramType, types.Undefined)
				}
				if !c.isArgumentAssignableWithExpansion(elem, paramType) {
					if allOk {
						c.addErrorWithCode(spreadElement, errors.TS2345, c.argumentNotAssignableMessage(elem, paramType))
					}
					allOk = false
				}
			}
			effectiveArgIndex++
		} else {
			// Regular argument
			// Use contextual typing if we have a matching parameter type
			if ctx, seen := visited[argNode]; seen && effectiveArgIndex < len(paramTypes) &&
				sameArgContext(ctx, argNode.GetComputedType(), paramTypes[effectiveArgIndex]) {
				// Inference already visited it in this very context, or
				// the parameter is the argument's own type.
			} else if effectiveArgIndex < len(paramTypes) {
				paramType := paramTypes[effectiveArgIndex]
				// Use contextual typing for the argument. What its own type
				// gave a type parameter is no context for its functions.
				restore := func() {}
				if seen && ctx != nil {
					restore = c.keepImplicitAny(argNode)
				}
				c.visitWithContext(argNode, &ContextualType{
					ExpectedType: paramType,
					IsContextual: true,
					Optional:     effectiveArgIndex < len(isOptional) && isOptional[effectiveArgIndex],
				})
				restore()
			} else if !isVariadicFunction {
				// No corresponding parameter type and function is not variadic.
				// Visit so the excess argument still gets type info / errors.
				// For variadic functions, the caller's variadic loop owns these
				// arguments — visiting here would double-emit checker errors.
				c.visit(argNode)
			}

			argType := argNode.GetComputedType()

			if effectiveArgIndex < len(paramTypes) {
				paramType := paramTypes[effectiveArgIndex]
				// Optional parameters implicitly accept undefined
				paramIsOptional := effectiveArgIndex < len(isOptional) && isOptional[effectiveArgIndex]
				if paramIsOptional {
					paramType = types.NewUnionType(paramType, types.Undefined)
				}
				if argType != nil && (!c.isArgumentAssignableWithExpansion(argType, paramType) || c.findExcessProperty(argNode, paramType) != nil) {
					// Like TypeScript, only the first argument that does not
					// fit is reported (getSignatureApplicabilityError).
					if allOk {
						if tag, isJSX := c.jsxAttributes[argNode]; isJSX {
							// A JSX element's attributes are reported as an
							// assignment, at the tag name.
							c.reportNotAssignable(tag, argNode, argType, paramType, headAssign)
						} else {
							c.reportNotAssignable(argNode, argNode, argType, paramType, headArgument)
						}
					}
					allOk = false
				}
			}
			effectiveArgIndex += 1
		}
	}

	return allOk
}

// sameArgContext reports whether visiting an argument against param can
// change nothing: inference already visited it in that context, or param is
// (a copy of) the argument's own type.
func sameArgContext(visitedCtx, argType, param types.Type) bool {
	if param == nil {
		return false
	}
	if visitedCtx != nil && (visitedCtx == param || visitedCtx.Equals(param)) {
		return true
	}
	return argType != nil && (argType == param || argType.Equals(param))
}

// checkSuperCallExpression handles super() constructor calls
func (c *Checker) checkSuperCallExpression(node *parser.CallExpression, superExpr *parser.SuperExpression) {
	debugPrintf("// [Checker CallExpr] Handling super() call\n")

	// Super calls are only valid in constructors
	nested := c.tscCompat && c.ctorFunctionDepth != 0 && c.functionNestingDepth != c.ctorFunctionDepth
	if c.currentClassContext == nil || c.currentClassContext.ContextType != types.AccessContextConstructor || nested {
		if c.computedNameDepth == c.functionNestingDepth+1 {
			c.reportSuperInComputedName(superExpr)
			node.SetComputedType(types.Any)
			return
		}
		c.addErrorWithCode(superExpr, errors.TS2337, "Super calls are not permitted outside constructors or in nested functions inside constructors.")
		node.SetComputedType(types.Any)
		return
	}

	// Get the current class instance type from the checker state
	classInstanceType := c.currentClassInstanceType
	if classInstanceType == nil || classInstanceType.ClassMeta == nil {
		c.addError(node, "super() can only be used within a class context")
		node.SetComputedType(types.Any)
		return
	}

	// Check if the current class has a superclass
	superClassName := classInstanceType.ClassMeta.SuperClassName
	if superClassName == "" {
		c.reportSuperWithoutBase(node, classInstanceType, true)
		for _, argNode := range node.Arguments {
			c.visit(argNode)
		}
		node.SetComputedType(types.Any)
		return
	}

	c.checkSuperArguments(node, superExpr, classInstanceType)
	// The result type is void (constructors don't return values in the normal sense)
	node.SetComputedType(types.Void)
}

func (c *Checker) checkCallExpression(node *parser.CallExpression) {
	c.markArgumentGenerators(node.Arguments)
	// --- UPDATED: Handle CallExpression with Overload Support ---
	// 1. Check the expression being called
	debugPrintf("// [Checker CallExpr] Checking call at line %d\n", node.Token.Line)

	// Special handling for Paserati.reflect<T>() intrinsic
	if c.isPaseratiReflectCall(node) {
		c.handlePaseratiReflect(node)
		return
	}

	// Special handling for super() calls
	if superExpr, isSuper := node.Function.(*parser.SuperExpression); isSuper {
		c.checkSuperCallExpression(node, superExpr)
		return
	}

	c.noteIndirectCallCallee(node.Function)
	c.noteImmediateFunction(node.Function)
	c.noteImmediateReturnContext(node)
	var funcNodeType types.Type
	isConstructCall := node.Function == c.presetCallee && c.presetCalleeType != nil
	if isConstructCall {
		// `new` checked as a call of the construct signatures; the
		// constructor expression has been visited.
		funcNodeType = c.presetCalleeType
		c.presetCallee = nil
	} else {
		c.lateCallee = node.Function
		c.visit(node.Function)
		funcNodeType = node.Function.GetComputedType()
	}

	// The receiver a method call passes as `this`, for signatures that
	// declare an explicit `this` parameter.
	savedReceiver := c.callReceiver
	c.callReceiver = nil
	if receiver := calleeReceiver(node.Function); receiver != nil {
		c.callReceiver = receiver.GetComputedType()
	}
	if c.callReceiver != nil {
		c.callReceiver = types.RemoveNullishTypes(c.callReceiver)
	}
	defer func() { c.callReceiver = savedReceiver }()
	if !isConstructCall {
		receiver := c.callReceiver
		defer func() { c.checkCallThisContext(node, funcNodeType, receiver) }()
	}
	debugPrintf("// [Checker CallExpr] Function type resolved to: %T (%v)\n", funcNodeType, funcNodeType)

	if funcNodeType == nil {
		// Error visiting the function expression itself
		funcIdent, isIdent := node.Function.(*parser.Identifier)
		errMsg := "cannot determine type of called expression"
		if isIdent {
			errMsg = fmt.Sprintf("cannot determine type of called identifier '%s'", funcIdent.Value)
		}
		c.addError(node, errMsg)
		node.SetComputedType(types.Any)
		return
	}

	if c.checkCallTypeArguments(node, funcNodeType) {
		// TypeScript resolves a call with a bad type-argument list as an
		// error call: arguments are still checked, but nothing is matched.
		for _, argNode := range node.Arguments {
			c.visit(argNode)
		}
		node.SetComputedType(types.Any)
		return
	}

	funcNodeType = c.stripNullishCallee(node, c.openMembers(funcNodeType))
	// A callee typed by an alias imported from a module in an import cycle
	// before it was declared (`formatter: AnyProcedureErrorFormatter`).
	if ref, ok := funcNodeType.(*types.GenericTypeAliasForwardReference); ok {
		if resolved := c.resolveTypeAlias(ref); resolved != nil {
			funcNodeType = resolved
		}
	}
	written := node.Arguments
	node.Arguments = c.effectiveArguments(written)
	defer func() { node.Arguments = written }()
	c.markContextuallyTypedArguments(node.Arguments, funcNodeType)
	if c.noImplicitAny {
		c.markFunctionsUnder(node.Function, 5) // an immediately invoked function takes its parameter types from the arguments
	}

	if funcNodeType == types.Any {
		// Allow calling 'any', result is 'any'. Check args against 'any'.
		for _, argNode := range node.Arguments {
			c.visit(argNode) // Visit args even if function is 'any'
		}
		if t := c.commonJSRequireType(node); t != nil {
			node.SetComputedType(t)
			return
		}
		node.SetComputedType(types.Any)
		return
	}

	// Handle TypeParameterType by checking its constraint
	if typeParamType, ok := funcNodeType.(*types.TypeParameterType); ok {
		// Try to resolve the type parameter to its constraint or a concrete type
		if typeParamType.Parameter != nil && typeParamType.Parameter.Constraint != nil {
			constraintType := typeParamType.Parameter.Constraint
			if checkerDebug {
				debugPrintf("// [Checker CallExpr] Type parameter '%s' has constraint: %s\n",
					typeParamType.Parameter.Name, constraintType.String())
			}

			// If the constraint is callable, use it for the call
			if objType, ok := constraintType.(*types.ObjectType); ok && objType.IsCallable() {
				// Use the constraint type instead of the type parameter
				funcNodeType = constraintType
				if checkerDebug {
					debugPrintf("// [Checker CallExpr] Using constraint type for type parameter call: %s\n", constraintType.String())
				}
			} else {
				// If constraint is not callable, this is an error
				c.reportNotCallable(node, funcNodeType)
				node.SetComputedType(types.Any)
				return
			}
		} else {
			// Type parameter without constraint or with 'any' constraint - assume it could be callable
			// but we can't verify at compile time
			c.reportNotCallable(node, funcNodeType)
			node.SetComputedType(types.Any)
			return
		}
	}

	// Handle GenericType (for generic methods in interfaces)
	// When calling a generic method, extract the body (the callable function type)
	if u, ok := funcNodeType.(*types.UnionType); ok {
		funcNodeType = genericMethodsCallable(u)
	}
	if genericType, ok := funcNodeType.(*types.GenericType); ok {
		// The body should be the callable function type
		if bodyObj, ok := genericType.Body.(*types.ObjectType); ok && bodyObj.IsCallable() {
			if checkerDebug {
				debugPrintf("// [Checker CallExpr] Calling generic method, using body type: %s\n", bodyObj.String())
			}
			funcNodeType = genericMethodCallable(genericType, bodyObj)
		} else {
			c.addError(node, fmt.Sprintf("cannot call generic type '%s' (body is not callable)", funcNodeType.String()))
			node.SetComputedType(types.Any)
			return
		}
	}

	// An intersection is callable with the call signatures of its members
	// (vitest's `test` is `ChainableTestAPI & ExtendedAPI & Hooks & {...}`).
	if inter, ok := funcNodeType.(*types.IntersectionType); ok && !c.hasConflictingDiscriminant(inter) {
		if sigs := c.intersectionCallSignatures(inter, 0); len(sigs) > 0 {
			callable := types.NewObjectType()
			callable.Materialize()
			callable.CallSignatures = sigs
			funcNodeType = callable
		} else if slices.ContainsFunc(inter.Types, c.isUntypedCallTarget) {
			// T & Function (typeof x === "function" on a type parameter):
			// an untyped call.
			for _, argNode := range node.Arguments {
				c.visit(argNode)
			}
			node.SetComputedType(types.Any)
			return
		}
	}

	// A union of callable object types calls through tsc's union
	// signatures (see unionSignatures).
	if unionType, isUnion := funcNodeType.(*types.UnionType); isUnion {
		if sigs, ok := c.unionSignatures(unionType, false); ok {
			if len(sigs) == 0 {
				var at parser.Node = node.Function
				if member, ok := at.(*parser.MemberExpression); ok {
					at = member.Property
				}
				c.addErrorWithCode(at, "TS2349", fmt.Sprintf("This expression is not callable.\n  Each member of the union type '%s' has signatures, but none of those signatures are compatible with each other.", unionType.String()))
				for _, argNode := range node.Arguments {
					c.visit(argNode)
				}
				node.SetComputedType(types.Any)
				return
			}
			combined := types.NewObjectType()
			combined.Materialize()
			combined.CallSignatures = sigs
			funcNodeType = combined
		}
	}

	// An indexed access whose base constraint is any (TRoot['ctx'] of a
	// TRoot extends { ctx: any }) is called untyped; in a union it is not.
	if c.isAnyConstrainedAccess(funcNodeType) {
		for _, argNode := range node.Arguments {
			c.visit(argNode)
		}
		node.SetComputedType(types.Any)
		return
	}

	// Handle union of callable types - e.g. string.includes | Uint8Array.includes
	if unionType, isUnion := funcNodeType.(*types.UnionType); isUnion {
		// Visit arguments
		for _, argNode := range node.Arguments {
			c.visit(argNode)
		}
		// Check that all members are callable and collect return types
		var returnTypes []types.Type
		allCallable := true
		for _, member := range unionType.Types {
			if objMember, ok := member.(*types.ObjectType); ok && objMember.IsCallable() {
				if len(objMember.CallSigs()) > 0 {
					returnTypes = append(returnTypes, objMember.CallSigs()[0].ReturnType)
				}
			} else {
				allCallable = false
				break
			}
		}
		if allCallable && len(returnTypes) > 0 {
			if len(returnTypes) == 1 {
				node.SetComputedType(returnTypes[0])
			} else {
				node.SetComputedType(types.NewUnionType(returnTypes...))
			}
			return
		}
		// Fall through to error if not all callable
		c.reportNotCallable(node, funcNodeType)
		for _, argNode := range node.Arguments {
			c.visit(argNode)
		}
		node.SetComputedType(types.Any)
		return
	}

	// Handle callable ObjectType with unified approach
	objType, ok := funcNodeType.(*types.ObjectType)
	if !ok {
		c.reportNotCallable(node, funcNodeType)
		for _, argNode := range node.Arguments {
			c.visit(argNode)
		}
		node.SetComputedType(types.Any)
		return
	}

	if !objType.IsCallable() {
		if c.isUntypedCallTarget(objType) {
			// tsc's untyped call: a Function value takes any arguments.
			for _, argNode := range node.Arguments {
				c.visit(argNode)
			}
			node.SetComputedType(types.Any)
			return
		}
		c.reportNotCallable(node, funcNodeType)
		for _, argNode := range node.Arguments {
			c.visit(argNode)
		}
		node.SetComputedType(types.Any)
		return
	}

	if len(objType.CallSigs()) == 0 {
		c.reportNotCallable(node, funcNodeType)
		node.SetComputedType(types.Any)
		return
	}

	// Handle overloaded functions (multiple call signatures)
	if len(objType.CallSigs()) > 1 {
		if checkerDebug {
			debugPrintf("// [Checker CallExpr] Processing overloaded function with %d signatures\n", len(objType.CallSigs()))
		}
		c.checkOverloadedCallUnified(node, objType)
		return
	}

	// Handle single call signature
	funcSignature := withTupleRestExpanded(objType.CallSigs()[0])

	if checkerDebug {
		debugPrintf("// [Checker CallExpr] Processing function signature: %s, IsVariadic: %t\n", funcSignature.String(), funcSignature.IsVariadic)
	}

	// Check if this is a generic function call that needs type inference
	isGeneric := c.infersTypeArguments(funcSignature)
	if checkerDebug {
		debugPrintf("// [Checker CallExpr] isGenericSignature returned: %t for signature: %s\n", isGeneric, funcSignature.String())
	}
	if isGeneric {
		debugPrintf("// [Checker CallExpr] Detected generic function call, attempting type inference\n")
		inferredSignature := c.inferGenericFunctionCall(node, funcSignature)
		argContexts := c.lastArgContexts
		c.lastArgContexts = nil
		if inferredSignature != nil {
			c.skipArgContexts = argContexts
			if checkerDebug {
				debugPrintf("// [Checker CallExpr] Type inference successful, using inferred signature: %s\n", inferredSignature.String())
			}
			funcSignature = withTupleRestExpanded(inferredSignature)
		} else {
			debugPrintf("// [Checker CallExpr] Type inference failed, using original signature with type parameters\n")
		}
	}

	funcSignature = iifeSignature(node.Function, funcSignature, len(written))
	if c.reportSpreadArity(node.Arguments, funcSignature) {
		for _, arg := range node.Arguments {
			c.visit(arg)
		}
		c.skipArgContexts = nil
		node.SetComputedType(funcSignature.ReturnType)
		return
	}

	// --- MODIFIED Arity and Argument Type Checking ---
	// First validate all spread arguments
	hasSpreadErrors := false
	for _, arg := range node.Arguments {
		if spreadElement, isSpread := arg.(*parser.SpreadElement); isSpread {
			if !c.validateSpreadArgument(spreadElement) {
				hasSpreadErrors = true
			}
		}
	}

	// If there are spread errors, skip detailed arity checking as it's meaningless
	if hasSpreadErrors {
		c.skipArgContexts = nil
		node.SetComputedType(funcSignature.ReturnType)
		return
	}

	// Calculate effective argument count, expanding spread elements
	actualArgCount := c.calculateEffectiveArgCount(node.Arguments)
	skipArityCheck := actualArgCount == -1 // -1 signals unknown length arrays in spreads
	if skipArityCheck {
		debugPrintf("// [Checker CallExpr] Skipping arity check due to unknown-length array spreads\n")
	} else {
		if checkerDebug {
			debugPrintf("// [Checker CallExpr] actualArgCount after spread expansion: %d (from %d raw arguments)\n", actualArgCount, len(node.Arguments))
		}
	}

	if funcSignature.IsVariadic {
		// --- Variadic Function Check ---
		debugPrintf("// [Checker CallExpr] Checking variadic function, RestParameterType: %T (%v)\n", funcSignature.RestParameterType, funcSignature.RestParameterType)
		if funcSignature.RestParameterType == nil {
			c.addError(node, "internal checker error: variadic function type must have a rest parameter type")
			node.SetComputedType(types.Any) // Error state
			return
		}

		// Calculate minimum required arguments (excluding optional parameters)
		minExpectedArgs := len(funcSignature.ParameterTypes)
		if len(funcSignature.OptionalParams) == len(funcSignature.ParameterTypes) {
			// Count required parameters from the end
			for i := len(funcSignature.ParameterTypes) - 1; i >= 0; i-- {
				if funcSignature.OptionalParams[i] {
					minExpectedArgs--
				} else {
					break // Stop at first required parameter from the end
				}
			}
		}
		// Trailing parameters that accept void may be omitted.
		for minExpectedArgs > 0 && types.AcceptsVoid(funcSignature.ParameterTypes[minExpectedArgs-1]) {
			minExpectedArgs--
		}

		if !skipArityCheck && actualArgCount < minExpectedArgs {
			c.addErrorAtCallee(node, errors.TS2555, fmt.Sprintf("Expected at least %d arguments, but got %d.", minExpectedArgs, actualArgCount))
			// Don't check args if minimum count isn't met.
		} else {
			// Check fixed arguments with spread expansion support
			// tsc reports only the first argument that does not fit.
			argErr := !c.checkFixedArgumentsWithSpread(node.Arguments, funcSignature.ParameterTypes, funcSignature.IsVariadic, funcSignature.OptionalParams)

			// Check variadic arguments — always, even when the fixed-args
			// check reported errors. Variadic args own their own visit (since
			// checkFixedArgumentsWithSpread skips visiting beyond fixed params
			// for variadic functions to avoid double-emission); if we skipped
			// this branch on fixed-args failure, errors in variadic args would
			// be silently dropped.
			{
				variadicParamType := funcSignature.RestParameterType
				arrayType, isArray := variadicParamType.(*types.ArrayType)
				if !isArray {
					c.visitRemainingArguments(node.Arguments, len(funcSignature.ParameterTypes))
					if !argErr {
						c.checkTupleUnionRest(node.Arguments, len(funcSignature.ParameterTypes), variadicParamType)
					}
				} else {
					variadicElementType := arrayType.ElementType
					if variadicElementType == nil { // Should not happen with valid types
						variadicElementType = types.Any
					}
					// Check remaining arguments against the element type - start after all fixed parameters
					for i := len(funcSignature.ParameterTypes); i < len(node.Arguments); i++ {
						argNode := node.Arguments[i]

						// --- Handle spread elements in variadic functions ---
						if spreadElement, isSpread := argNode.(*parser.SpreadElement); isSpread {
							// Validate the spread argument for variadic functions
							// For variadic functions, pass empty slice since we don't use contextual typing
							if !c.validateSpreadArgument(spreadElement) {
								continue // Error already reported
							}

							c.visit(spreadElement.Argument)
							argType := spreadOperandType(spreadElement.Argument.GetComputedType())
							if argType == nil {
								continue
							}

							if c.isSpreadableIterableType(argType) {
								spreadElementType := c.getSpreadElementType(argType)
								if !argErr && !c.rel.IsAssignable(spreadElementType, variadicElementType) {
									argErr = true
									c.addErrorWithCode(spreadElement, errors.TS2345, c.argumentNotAssignableMessage(spreadElementType, variadicElementType))
								}
								continue
							}
							if !argErr && !c.rel.IsAssignable(argType, variadicParamType) {
								argErr = true
								c.addErrorWithCode(spreadElement, errors.TS2345, c.argumentNotAssignableMessage(argType, variadicParamType))
							}
						} else {
							// Regular arguments in variadic part
							// Use contextual typing with the variadic element type
							c.visitWithContext(argNode, &ContextualType{
								ExpectedType: variadicElementType,
								IsContextual: true,
							})

							argType := argNode.GetComputedType()
							if argType == nil {
								continue
							}

							if !argErr && !c.assignableToFresh(argNode, argType, variadicElementType) {
								argErr = true
								c.reportRestArgument(argNode, argType, variadicElementType)
							}
						}
					}
				}
			}
		}
	} else {
		// --- Non-Variadic Function Check (Updated for Optional Parameters) ---
		expectedArgCount := len(funcSignature.ParameterTypes)

		// Calculate minimum required arguments (non-optional parameters)
		minRequiredArgs := expectedArgCount
		if len(funcSignature.OptionalParams) == expectedArgCount {
			// Count required parameters from the end
			for i := expectedArgCount - 1; i >= 0; i-- {
				if funcSignature.OptionalParams[i] {
					minRequiredArgs--
				} else {
					break // Stop at first required parameter from the end
				}
			}
		}
		// Trailing parameters that accept void may be omitted.
		for minRequiredArgs > 0 && types.AcceptsVoid(funcSignature.ParameterTypes[minRequiredArgs-1]) {
			minRequiredArgs--
		}

		if !skipArityCheck && actualArgCount < minRequiredArgs {
			c.reportArity(node, node.Arguments, minRequiredArgs, expectedArgCount, actualArgCount)
			// Continue checking assignable args anyway? Let's stop if arity wrong.
		} else if !skipArityCheck && actualArgCount > expectedArgCount {
			// Too many arguments for a non-variadic signature. Mirrors the
			// too-many check already done for super() and `new` calls above.
			c.reportArity(node, node.Arguments, minRequiredArgs, expectedArgCount, actualArgCount)
		} else {
			// Check argument types with spread expansion support
			c.checkFixedArgumentsWithSpread(node.Arguments, funcSignature.ParameterTypes, funcSignature.IsVariadic, funcSignature.OptionalParams)
		}
	}
	// --- END MODIFIED Checking ---
	c.skipArgContexts = nil

	// Set Result Type - check if we need to resolve parameterized forward references
	resultType := funcSignature.ReturnType

	// If the result type is a ParameterizedForwardReferenceType with concrete type arguments,
	// we need to instantiate the generic type to get a proper object type
	if paramRef, ok := resultType.(*types.ParameterizedForwardReferenceType); ok {
		if checkerDebug {
			debugPrintf("// [Checker CallExpr] Result type is parameterized forward reference: %s\n", paramRef.String())
		}

		// Try to resolve the generic class and instantiate it
		if resolvedType := c.resolveParameterizedForwardReference(paramRef); resolvedType != nil {
			if checkerDebug {
				debugPrintf("// [Checker CallExpr] Resolved parameterized type to: %T (%s)\n", resolvedType, resolvedType.String())
			}
			resultType = resolvedType
		}
	}

	resultType = c.narrowSearchResult(node, resultType)

	if checkerDebug {
		debugPrintf("// [Checker CallExpr] Setting result type from func '%s'. ReturnType from Sig: %T (%v)\n", node.Function.String(), resultType, resultType)
	}
	node.SetComputedType(resultType)

}

func (c *Checker) callTargetAcceptsTypeArguments(funcNodeType types.Type) bool {
	switch typ := funcNodeType.(type) {
	case *types.GenericType:
		return true
	case *types.ObjectType:
		for _, sig := range typ.CallSigs() {
			if c.isGenericSignature(sig) {
				return true
			}
		}
		return false
	case *types.TypeParameterType:
		if typ.Parameter != nil && typ.Parameter.Constraint != nil {
			return c.callTargetAcceptsTypeArguments(typ.Parameter.Constraint)
		}
		return false
	default:
		return false
	}
}

// firstOverloadContext is the contextual type of the i-th argument of node, a
// call with the overloads of callee, if it is an arrow function without
// parameters: what it returns is checked once, for the first overload the
// call may mean. The arrow is nil for other arguments.
func (c *Checker) firstOverloadContext(node *parser.CallExpression, callee *types.ObjectType, i int) (*parser.ArrowFunctionLiteral, types.Type) {
	arrow, ok := node.Arguments[i].(*parser.ArrowFunctionLiteral)
	if !ok || len(arrow.Parameters) > 0 || arrow.RestParameter != nil || arrow.ReturnTypeAnnotation != nil {
		return nil, nil
	}
	for _, sig := range callee.CallSigs() {
		if acceptsArgumentCount(sig, node.Arguments) {
			if t, ok := parameterTypeAt(sig, i).(*types.ObjectType); ok && len(t.CallSigs()) == 1 && !c.typeContainsTypeParameter(t) {
				return arrow, t
			}
			break
		}
	}
	return nil, nil
}

// checkOverloadedCallUnified handles function calls to overloaded functions using unified ObjectType
func (c *Checker) checkOverloadedCallUnified(node *parser.CallExpression, objType *types.ObjectType) {
	outerCallbacks := c.typedCallbacks
	c.typedCallbacks = map[parser.Expression]types.Type{}
	defer func() { c.typedCallbacks = outerCallbacks }()

	// Visit all arguments first. A context-sensitive one (a callback with
	// untyped parameters) is typed by the overload chosen for it, as tsc
	// does: visited here only to choose, without its diagnostics.
	var argTypes []types.Type
	sensitive := make(map[int]bool)
	for i, argNode := range node.Arguments {
		if c.isContextSensitiveArg(argNode) {
			sensitive[i] = true
			c.speculate(func() { c.visit(argNode) })
		} else if arrow, context := c.firstOverloadContext(node, objType, i); arrow != nil {
			done := c.inferFromArrow(arrow, true)
			c.visitWithContext(arrow, &ContextualType{ExpectedType: context, IsContextual: true})
			done()
		} else {
			c.visit(argNode)
		}
		argType := argNode.GetComputedType()
		if argType == nil {
			argType = types.Any
		}
		if _, isSpread := argNode.(*parser.SpreadElement); isSpread {
			argType = c.getSpreadElementType(argType)
		}
		// An empty array literal has no context here to give it an element
		// type; like tsc's `never[]` it fits any array parameter.
		if lit, ok := argNode.(*parser.ArrayLiteral); ok && len(lit.Elements) == 0 {
			if arr, ok := argType.(*types.ArrayType); ok && arr.ElementType == types.Unknown {
				argType = &types.ArrayType{ElementType: types.Never}
			}
		}
		argTypes = append(argTypes, argType)
	}

	// Explicit type arguments select the overloads that take that many and
	// instantiate them, as tsc does; the others are not candidates.
	if len(node.TypeArguments) > 0 {
		var candidates []*types.Signature
		for _, sig := range objType.CallSigs() {
			min, max, known := c.signatureTypeArgumentRange(sig)
			if !known || len(node.TypeArguments) < min || len(node.TypeArguments) > max {
				continue
			}
			typeParams := c.extractTypeParametersFromSignature(sig)
			solution := make(map[*types.TypeParameter]types.Type, len(node.TypeArguments))
			for i, typeArgExpr := range node.TypeArguments {
				typeArg := c.resolveTypeAnnotation(typeArgExpr)
				if typeArg == nil {
					typeArg = types.Any
				}
				if i < len(typeParams) {
					solution[typeParams[i]] = typeArg
				}
			}
			if len(objType.CallSigs()) == 1 {
				c.checkExplicitTypeArgConstraints(typeParams, node.TypeArguments, solution)
			}
			c.applyTypeParameterDefaults(sig, solution)
			candidates = append(candidates, c.substituteTypeParameters(sig, solution))
		}
		if len(candidates) > 0 {
			objType = types.NewObjectType()
			objType.Materialize()
			objType.CallSignatures = candidates
		}
	}

	candidates := objType.CallSigs()

	// Generic overloads called without explicit type arguments are matched
	// through the signature their type parameters infer from the arguments.
	// sigArgTypes are the argument types as such an overload types them.
	sigArgTypes := map[int][]types.Type{}
	if len(node.TypeArguments) > 0 {
		for i, sig := range candidates {
			inSig := slices.Clone(argTypes)
			for j, arg := range node.Arguments {
				inSig[j] = c.overloadArgType(arg, argTypes[j], parameterTypeAt(sig, j))
			}
			sigArgTypes[i] = inSig
		}
	} else {
		var inferred []*types.Signature
		for i, sig := range objType.CallSigs() {
			if !c.infersTypeArguments(sig) {
				continue
			}
			savedSpreads := c.inferSpreadArgs
			c.inferSpreadArgs = nil // an enclosing call's arguments, not these
			inSig := slices.Clone(argTypes)
			for j, arg := range node.Arguments {
				inSig[j] = c.overloadArgType(arg, argTypes[j], parameterTypeAt(sig, j))
			}
			sigArgTypes[i] = inSig
			carried := c.carriedTypeParams
			c.carriedTypeParams = nil
			_, solution := c.inferFromGenericArguments(sig, inSig, slices.Clone(inSig), nil)
			c.carriedTypeParams = carried
			c.inferSpreadArgs = savedSpreads
			maps.DeleteFunc(solution, func(tp *types.TypeParameter, _ types.Type) bool {
				return !slices.Contains(sig.TypeParameters, tp) && c.isTypeParameterInScope(tp)
			})
			// An argument that violates a constraint does not fit the overload.
			// One without inferences takes its default.
			if solution == nil {
				solution = map[*types.TypeParameter]types.Type{}
			}
			c.withCallOuterSubstitution(sig, func() {
				c.applyTypeParameterDefaults(sig, solution)
				c.applyTypeParameterConstraints(sig, node.Arguments, solution)
				c.fallBackToConstraints(solution)
			})
			if len(solution) == 0 {
				continue
			}
			if inferred == nil {
				inferred = append([]*types.Signature(nil), objType.CallSigs()...)
			}
			inferred[i] = c.substituteTypeParameters(sig, solution)
		}
		if inferred != nil {
			objType = types.NewObjectType()
			objType.Materialize()
			objType.CallSignatures = inferred
		}
	}

	// `(...args: [A, B?])` takes what `(a: A, b?: B)` does.
	expanded := make([]*types.Signature, len(objType.CallSigs()))
	for i, sig := range objType.CallSigs() {
		expanded[i] = c.withOptionalParameters(withTupleRestExpanded(sig))
	}
	objType = types.NewObjectType()
	objType.Materialize()
	objType.CallSignatures = expanded

	// Try to find the best matching signature
	signatureIndex := -1
	var resultType types.Type

	// chooseOverload: with several candidates a first pass requires arguments
	// to be subtypes of the parameters (an `any` argument only fits an `any`
	// or `unknown` parameter); only if that finds nothing are plain
	// assignability and the first fitting candidate used.
	passes := 1
	if len(objType.CallSigs()) > 1 {
		passes = 2
	}
	for pass := 0; pass < passes && signatureIndex == -1; pass++ {
		c.overloadStrictAny = passes == 2 && pass == 0
		for i, signature := range objType.CallSigs() {
			argTypes := argTypes
			if inSig, ok := sigArgTypes[i]; ok {
				argTypes = inSig
			}
			// Check if this signature can accept the given arguments
			var isMatching bool
			if !acceptsArgumentCount(signature, node.Arguments) {
				continue
			}

			if signature.IsVariadic {
				fixedArgs := min(len(signature.ParameterTypes), len(argTypes))
				{
					// Check fixed parameters first
					fixedMatch := true
					for j := 0; j < fixedArgs; j++ {
						if !c.overloadArgMatches(node, j, argTypes[j], signature.ParameterTypes[j]) {
							fixedMatch = false
							break
						}
					}

					if fixedMatch {
						// Check remaining arguments against rest parameter type
						if signature.RestParameterType != nil {
							// Extract element type from rest parameter array type
							var elementType types.Type = types.Any
							if arrayType, ok := signature.RestParameterType.(*types.ArrayType); ok {
								elementType = arrayType.ElementType
							}

							// Check all remaining arguments against element type
							variadicMatch := true
							for j := fixedArgs; j < len(argTypes); j++ {
								if !c.overloadArgMatches(node, j, argTypes[j], elementType) {
									variadicMatch = false
									break
								}
							}
							isMatching = variadicMatch
						} else {
							isMatching = true // No rest parameter type specified, assume compatible
						}
					}
				}
			} else {
				// Check if all argument types are assignable to parameter types
				allMatch := true
				for j, argType := range argTypes {
					paramType := signature.ParameterTypes[j]
					if !c.overloadArgMatches(node, j, argType, paramType) {
						allMatch = false
						break
					}
				}
				isMatching = allMatch
			}

			if isMatching {
				signatureIndex = i
				resultType = signature.ReturnType
				break // Found the first matching signature
			}
		}
	}
	c.overloadStrictAny = false

	if signatureIndex == -1 {
		// No matching signature found
		c.reportOverloadFailure(node, func(sig *types.Signature) []types.Type {
			if i := slices.Index(objType.CallSigs(), sig); sigArgTypes[i] != nil {
				return sigArgTypes[i]
			}
			return argTypes
		}, objType.CallSigs())
		// With one overload taking this many arguments, that one types the
		// callbacks and the call has its return type (tsc's
		// candidateForArgumentError).
		var result types.Type = types.Any
		var withArity []*types.Signature
		for _, sig := range objType.CallSigs() {
			if acceptsArgumentCount(sig, node.Arguments) {
				withArity = append(withArity, sig)
			}
		}
		for i := range sensitive {
			if paramType := c.failedCallbackContext(node, withArity, argTypes, sensitive, i); paramType != nil {
				c.visitFailedCallback(node.Arguments[i], paramType)
				continue
			}
			c.visit(node.Arguments[i])
		}
		if len(withArity) == 1 && withArity[0].ReturnType != nil && !c.typeContainsTypeParameter(withArity[0].ReturnType) {
			result = withArity[0].ReturnType
		}
		node.SetComputedType(result)
		return
	}

	// Found a matching signature
	matchedSignature := objType.CallSigs()[signatureIndex]
	if original := candidates[signatureIndex]; len(node.TypeArguments) == 0 && c.infersTypeArguments(original) {
		// Its type parameters are inferred again with the callbacks
		// contextually typed, as for a single generic signature (and an
		// uninferred one takes its default).
		inferred := c.inferGenericFunctionCall(node, original)
		c.lastArgContexts = nil
		if inferred == nil {
			inferred = c.inferredFromAny(node, original)
		}
		matchedSignature, resultType = inferred, inferred.ReturnType
		for i := range sensitive {
			if paramType := parameterTypeAt(matchedSignature, i); paramType != nil {
				c.markContextuallyTypedFunction(node.Arguments[i], paramType)
			}
		}
	} else if len(sensitive) > 0 {
		for i := range sensitive {
			if paramType := parameterTypeAt(matchedSignature, i); paramType != nil {
				c.visitWithContext(node.Arguments[i], &ContextualType{ExpectedType: paramType})
			} else {
				c.visit(node.Arguments[i])
			}
		}
		for i := range sensitive {
			if paramType := parameterTypeAt(matchedSignature, i); paramType != nil {
				c.markContextuallyTypedFunction(node.Arguments[i], paramType)
			}
		}
	}
	if checkerDebug {
		debugPrintf("// [Checker OverloadCall] Found matching signature %d: %s for call with args (%v)\n",
			signatureIndex, matchedSignature.String(), argTypes)
	}

	// Set the result type from the matched signature
	node.SetComputedType(resultType)
	if checkerDebug {
		debugPrintf("// [Checker OverloadCall] Set result type to: %s\n", resultType.String())
	}
}

// dropUncarried makes unknown what sig's type parameters were inferred to be
// from the parameters of a generic function argument when that waits for the
// argument's own type parameters, `P` as Props<T> from `<T>(p: Props<T>) => 1`:
// only a call that returns a function can carry T on (tsc's
// instantiateTypeWithSingleGenericCallSignature).
func dropUncarried(sig *types.Signature, argTypes []types.Type, solution map[*types.TypeParameter]types.Type) {
	if ret, ok := sig.ReturnType.(*types.ObjectType); ok && ret.IsCallable() {
		return
	}
	for _, arg := range argTypes {
		fn, ok := arg.(*types.ObjectType)
		if !ok || len(fn.CallSigs()) != 1 || len(fn.CallSigs()[0].TypeParameters) == 0 {
			continue
		}
		for tp, t := range solution {
			if slices.Contains(fn.CallSigs()[0].ParameterTypes, t) && isTypeOperator(t) && partWaits(t, 0) {
				solution[tp] = types.Unknown
			}
		}
	}
}

// failedCallbackContext is the parameter type that types callback i of a call
// that fits none of the overloads withArity, which take as many arguments:
// that of the only one, or of the first whose other parameters take the
// arguments and which takes a function there, whose parameters tsc fixes when
// it tries that overload. nil when there is none.
func (c *Checker) failedCallbackContext(node *parser.CallExpression, withArity []*types.Signature, argTypes []types.Type, sensitive map[int]bool, i int) types.Type {
	if len(withArity) == 1 {
		return parameterTypeAt(withArity[0], i)
	}
	for _, sig := range withArity {
		paramType := parameterTypeAt(sig, i)
		fn, ok := types.RemoveNullishTypes(paramType).(*types.ObjectType)
		if !ok || len(fn.CallSigs()) != 1 {
			continue
		}
		fits := true
		for j, t := range argTypes {
			if pt := parameterTypeAt(sig, j); !sensitive[j] && pt != nil && !c.overloadArgMatches(node, j, t, pt) {
				fits = false
				break
			}
		}
		if fits {
			return paramType
		}
	}
	return nil
}

// visitFailedCallback checks a callback of a call that fits no overload: its
// parameters take their types from paramType, but what it returns is not
// related to paramType again, which the call's error is about.
func (c *Checker) visitFailedCallback(arg parser.Expression, paramType types.Type) {
	if arrow, ok := arg.(*parser.ArrowFunctionLiteral); ok && !c.uncheckedArrows[arrow] {
		if c.uncheckedArrows == nil {
			c.uncheckedArrows = map[*parser.ArrowFunctionLiteral]bool{}
		}
		c.uncheckedArrows[arrow] = true
		defer delete(c.uncheckedArrows, arrow)
	}
	c.visitWithContext(arg, &ContextualType{ExpectedType: paramType})
}

// infersTypeArguments reports whether a call of sig infers type parameters. An
// enclosing declaration's own is a type like any other there: the T of the
// T[] that `xs.reduce((n, x) => n + 1, 0)` is called on does not become number.
func (c *Checker) infersTypeArguments(sig *types.Signature) bool {
	saved := c.fixInScopeTypeParams
	c.fixInScopeTypeParams = true
	defer func() { c.fixInScopeTypeParams = saved }()
	return c.isGenericSignature(sig)
}

// isTypeParameterInScope reports whether the code being checked is inside the
// declaration of tp.
func (c *Checker) isTypeParameterInScope(tp *types.TypeParameter) bool {
	if tp == nil {
		return false
	}
	inScope, ok := c.env.ResolveTypeParameter(tp.Name)
	return ok && inScope == tp
}

// isGenericSignature checks if a function signature contains unresolved type parameters
func (c *Checker) isGenericSignature(sig *types.Signature) bool {
	if len(sig.TypeParameters) > 0 {
		return true
	}

	// Track visited types to prevent infinite recursion in self-referencing types
	visited := make(map[types.Type]bool)
	// The own type parameters of generic function types met on the way.
	bound := map[*types.TypeParameter]bool{}

	// Helper function to check if a type contains type parameters
	var containsTypeParameters func(t types.Type) bool
	containsTypeParameters = func(t types.Type) bool {
		if t == nil {
			return false
		}
		// Check if we've already visited this type (cycle detection)
		if visited[t] {
			return false
		}
		visited[t] = true

		switch typ := t.(type) {
		case *types.StringMappingType:
			return containsTypeParameters(typ.Type)
		case *types.TemplateLiteralType:
			return slices.ContainsFunc(templateHoles(typ), containsTypeParameters)
		case *types.TypeParameterType:
			if bound[typ.Parameter] {
				return false
			}
			// The enclosing declaration's own type parameter is fixed at a
			// call, not inferred from its arguments.
			if c.fixInScopeTypeParams && c.isTypeParameterInScope(typ.Parameter) {
				return false
			}
			return true
		case *types.ReadonlyType:
			return containsTypeParameters(typ.InnerType)
		case *types.ArrayType:
			return containsTypeParameters(typ.ElementType)
		case *types.UnionType:
			for _, memberType := range typ.Types {
				if containsTypeParameters(memberType) {
					return true
				}
			}
			return false
		case *types.ObjectType:
			if typ.ClosedInstance || len(typ.GenericArgs) > 0 && (typ.Instantiates != nil || typ.GenericName != "") {
				// Its members mention what its arguments do. Asking them would
				// instantiate all they lead to: for one z.union, all of zod.
				for _, a := range typ.GenericArgs {
					if containsTypeParameters(a) {
						return true
					}
				}
				return false
			}
			if typ.OwnsThis() && !bound[types.PolymorphicThis] {
				// `this` in its members is the type itself.
				bound[types.PolymorphicThis] = true
				defer delete(bound, types.PolymorphicThis)
			}
			for _, __name := range types.SortedPropertyNames(typ.Props()) {
				propType := typ.Props()[__name]
				if containsTypeParameters(propType) {
					return true
				}
			}
			// Check call and construct signatures for type parameters
			for _, sig := range append(append([]*types.Signature(nil), typ.CallSigs()...), typ.ConstructSigs()...) {
				for _, tp := range sig.TypeParameters {
					bound[tp] = true
				}
				for _, paramType := range sig.ParameterTypes {
					if containsTypeParameters(paramType) {
						return true
					}
				}
				if sig.ReturnType != nil && containsTypeParameters(sig.ReturnType) {
					return true
				}
				if sig.RestParameterType != nil && containsTypeParameters(sig.RestParameterType) {
					return true
				}
			}
			return false
		case *types.ParameterizedForwardReferenceType:
			// Check type arguments for type parameters
			for _, typeArg := range typ.TypeArguments {
				if containsTypeParameters(typeArg) {
					return true
				}
			}
			return false
		case *types.InstantiatedType:
			// Promise<Out>: the arguments carry the parameters.
			for _, typeArg := range typ.TypeArguments {
				if containsTypeParameters(typeArg) {
					return true
				}
			}
			return false
		// Add more type cases as needed
		default:
			return false
		}
	}

	// Check parameter types
	for _, paramType := range sig.ParameterTypes {
		if containsTypeParameters(paramType) {
			return true
		}
	}

	// Check return type
	if sig.ReturnType != nil && containsTypeParameters(sig.ReturnType) {
		return true
	}

	// Check rest parameter type
	if sig.RestParameterType != nil && containsTypeParameters(sig.RestParameterType) {
		return true
	}

	return false
}

// isLikelyFunctionArgument checks if an argument node is likely a function (for two-phase inference)
func (c *Checker) isLikelyFunctionArgument(argNode parser.Expression, param types.Type) bool {
	switch arg := argNode.(type) {
	case *parser.FunctionLiteral, *parser.ArrowFunctionLiteral:
		return true
	case *parser.ArrayLiteral:
		// FIXME: one for a parameter of another type is not deferred.
		return isArrayContext(param) && c.isContextSensitive(arg, 0)
	case *parser.ObjectLiteral:
		// A literal holding a context-sensitive function (a method or
		// function-valued property with an unannotated parameter) is typed
		// once the other arguments have fixed what they can, as tsc defers
		// context-sensitive arguments. The rest of it is inferred from first
		// (partialLiteralType).
		return c.isContextSensitive(arg, 0)
	}
	return false
}

// isContextSensitive reports whether expr is a context-sensitive function or
// an object or array literal holding one, at any depth, as tsc's
// isContextSensitive does (`{ transformer: { serialize: (v) => v } }`).
func (c *Checker) isContextSensitive(expr parser.Expression, depth int) bool {
	if depth > 8 {
		return false
	}
	switch e := expr.(type) {
	case *parser.ObjectLiteral:
		for _, prop := range e.Properties {
			if prop != nil && c.isContextSensitive(prop.Value, depth+1) {
				return true
			}
		}
		return false
	case *parser.ArrayLiteral:
		for _, el := range e.Elements {
			if c.isContextSensitive(el, depth+1) {
				return true
			}
		}
		return false
	}
	return c.isContextSensitiveFunction(expr)
}

// partialLiteralType types an object or array literal argument for a parameter
// of type param without its context-sensitive members, speculatively (nothing
// is reported): tsc's first inference pass sees those members as
// non-inferrable. nil when nothing else is left.
func (c *Checker) partialLiteralType(lit parser.Expression, param types.Type) types.Type {
	partial := c.withoutContextSensitive(lit, param, 0)
	if partial == nil {
		return nil
	}
	var t types.Type
	c.speculate(func() {
		if isArrayLiteralNode(partial) && isArrayContext(param) {
			c.visitWithContext(partial, &ContextualType{ExpectedType: contextArray(param), IsContextual: true, OfParameter: true})
		} else {
			c.visit(partial)
		}
		t = partial.GetComputedType()
	})
	_, described := param.(*types.ObjectType)
	if obj, isObject := partial.(*parser.ObjectLiteral); isObject && !described && partial != lit {
		// A mapped type infers each property by itself, so cutting inside
		// them leaves T whole.
		_, mapped := param.(*types.MappedType)
		if !mapped || len(obj.Properties) < len(lit.(*parser.ObjectLiteral).Properties) {
			c.cutLiterals = append(c.cutLiterals, t)
		}
	}
	return t
}

// withoutContextSensitive is expr, for a parameter of type param, without the
// context-sensitive functions in it; nil when it is one or has nothing else. A
// literal inside another one that param does not describe is left out whole: a
// type parameter would be inferred from only a part of it.
func (c *Checker) withoutContextSensitive(expr parser.Expression, param types.Type, depth int) parser.Expression {
	if !c.isContextSensitive(expr, depth) {
		return expr
	}
	if ia, ok := param.(*types.IndexedAccessType); ok {
		if t := c.simplifiedIndexedAccess(ia, 0); t != nil {
			param = t
		}
	}
	switch e := expr.(type) {
	case *parser.ObjectLiteral:
		target, _ := param.(*types.ObjectType)
		mapped, _ := param.(*types.MappedType)
		if target == nil && mapped == nil && depth > 0 {
			return nil
		}
		partial := &parser.ObjectLiteral{BaseExpression: e.BaseExpression, Token: e.Token}
		for _, prop := range e.Properties {
			if prop == nil {
				continue
			}
			if c.isContextSensitive(prop.Value, depth+1) {
				name, ok := literalPatternKey(prop.Key)
				var member types.Type
				switch {
				case ok && target != nil:
					member = target.Props()[name]
				case ok && mapped != nil:
					member = mapped.ValueType
				default:
					continue
				}
				value := c.withoutContextSensitive(prop.Value, member, depth+1)
				if value == nil {
					continue
				}
				kept := *prop
				kept.Value = value
				prop = &kept
			}
			if _, computed := prop.Key.(*parser.ComputedPropertyName); computed {
				continue
			}
			partial.Properties = append(partial.Properties, prop)
		}
		if len(partial.Properties) == 0 {
			return nil
		}
		return partial
	case *parser.ArrayLiteral:
		if !isArrayContext(param) {
			return nil
		}
		partial := &parser.ArrayLiteral{BaseExpression: e.BaseExpression, Token: e.Token}
		for i, el := range e.Elements {
			kept := c.withoutContextSensitive(el, elementContext(param, i), depth+1)
			if kept == nil {
				break // the elements after it would change places
			}
			partial.Elements = append(partial.Elements, kept)
		}
		if len(partial.Elements) == 0 {
			return nil
		}
		return partial
	}
	return nil
}

// writtenParametersType is the type of a function argument whose parameters
// are all annotated, without its return type (nothing is reported); nil for
// any other argument and for a generic function.
func (c *Checker) writtenParametersType(arg parser.Expression) types.Type {
	switch fn := arg.(type) {
	case *parser.ArrowFunctionLiteral:
		if len(fn.TypeParameters) > 0 {
			return nil
		}
	case *parser.FunctionLiteral:
		if len(fn.TypeParameters) > 0 {
			return nil
		}
	default:
		return nil
	}
	params, rest := functionParameters(arg)
	if hasUnannotatedParams(arg) || len(params) == 0 && rest == nil {
		return nil
	}
	sig := &types.Signature{IsVariadic: rest != nil}
	c.speculate(func() {
		for _, p := range params {
			if p.IsThis {
				continue
			}
			sig.ParameterTypes = append(sig.ParameterTypes, c.resolveTypeAnnotation(p.TypeAnnotation))
			sig.OptionalParams = append(sig.OptionalParams, p.Optional || p.DefaultValue != nil)
		}
		if rest != nil {
			sig.RestParameterType = c.resolveTypeAnnotation(rest.TypeAnnotation)
		}
	})
	if slices.Contains(sig.ParameterTypes, nil) {
		return nil
	}
	return types.NewFunctionType(sig)
}

// hasUnannotatedParams reports whether expr is a function, arrow or method
// with a parameter that has no type annotation (a context-sensitive
// function).
func hasUnannotatedParams(expr parser.Expression) bool {
	params, rest := functionParameters(expr)
	if rest != nil && rest.TypeAnnotation == nil {
		return true
	}
	for _, p := range params {
		if p != nil && !p.IsThis && p.TypeAnnotation == nil {
			return true
		}
	}
	return false
}

// functionParameters is the parameter list of a function, arrow or method.
func functionParameters(expr parser.Expression) ([]*parser.Parameter, *parser.RestParameter) {
	switch fn := expr.(type) {
	case *parser.FunctionLiteral:
		return fn.Parameters, fn.RestParameter
	case *parser.ArrowFunctionLiteral:
		return fn.Parameters, fn.RestParameter
	case *parser.ShorthandMethod:
		return fn.Parameters, fn.RestParameter
	case *parser.MethodDefinition:
		if fn.Value != nil {
			return fn.Value.Parameters, fn.Value.RestParameter
		}
	}
	return nil, nil
}

// collectTypeParameterConstraintsPhase1 collects constraints only from non-nil argument types
func (c *Checker) collectTypeParameterConstraintsPhase1(sig *types.Signature, argTypes []types.Type) []TypeParameterConstraint {
	var constraints []TypeParameterConstraint
	if sig.ThisType != nil && c.callReceiver != nil {
		constraints = append(constraints, c.collectConstraintsFromType(sig.ThisType, c.callReceiver)...)
	}

	defer c.noteRestArity(sig, argTypes)()

	// For each parameter, if it contains type parameters, create constraints based on the argument type
	for i, paramType := range sig.ParameterTypes {
		if i >= len(argTypes) || argTypes[i] == nil {
			continue // Skip nil placeholders from phase 1
		}
		argType, matched := c.forOptionalParameter(sig, i, argTypes[i])
		if matched && !c.inferSensitive {
			continue // a callback still to be checked may say more
		}

		// Collect constraints from this parameter-argument pair
		savedTop, savedSig := c.inferTopParam, c.inferSig
		c.inferTopParam, c.inferSig = paramType, sig
		paramConstraints := c.collectConstraintsFromType(paramType, argType)
		c.inferTopParam, c.inferSig = savedTop, savedSig
		constraints = append(constraints, paramConstraints...)
	}

	if sig.RestParameterType != nil {
		if tuple := c.restArgsTuple(sig, argTypes); tuple != nil {
			// `...l: T`: T is the arguments' tuple (tsc's [R<1>, R<2>]).
			return append(constraints, c.collectConstraintsFromType(sig.RestParameterType, tuple)...)
		}
		for i := len(sig.ParameterTypes); i < len(argTypes); i++ {
			if argTypes[i] == nil {
				continue
			}
			constraints = append(constraints, c.collectRestArgConstraints(sig, i, argTypes[i])...)
		}
	}

	return constraints
}

// restArgsTuple is the tuple of the arguments bound to sig's rest parameter
// when that parameter is typed by a bare type parameter, or maps over one
// (`...ps: { [K in keyof T]: Parser<T[K]> }`), and none of them is a spread,
// else nil.
func (c *Checker) restArgsTuple(sig *types.Signature, argTypes []types.Type) types.Type {
	if mappedOverParameter(sig.RestParameterType) != nil {
		return c.mappedRestTuple(sig, argTypes)
	}
	rest, ok := sig.RestParameterType.(*types.TypeParameterType)
	if !ok {
		return nil
	}
	var elems []types.Type
	for i := len(sig.ParameterTypes); i < len(argTypes); i++ {
		if argTypes[i] == nil {
			return nil
		}
		if spread, known := c.inferSpreadArgs[i]; !known || spread {
			return nil
		}
		if rest.Parameter.Const {
			elems = append(elems, argTypes[i])
		} else {
			elems = append(elems, c.rel.GetWidenedType(argTypes[i]))
		}
	}
	tuple := &types.TupleType{ElementTypes: elems}
	if rest.Parameter.Const && !hasMutableArrayLikeMember(c.baseConstraint(rest, 0)) {
		return types.NewReadonlyType(tuple)
	}
	return tuple
}

// mappedRestTuple is restArgsTuple for a mapped type, which infers from the
// arguments as they are. The array of a last spread is the tuple's rest.
func (c *Checker) mappedRestTuple(sig *types.Signature, argTypes []types.Type) types.Type {
	first := len(sig.ParameterTypes)
	tuple := &types.TupleType{}
	for i := first; i < len(argTypes); i++ {
		spread, known := c.inferSpreadArgs[i]
		switch {
		case argTypes[i] == nil || !known:
			return nil
		case !spread:
			tuple.ElementTypes = append(tuple.ElementTypes, argTypes[i])
		default:
			arr, ok := argTypes[i].(*types.ArrayType)
			if !ok || i == first || i != len(argTypes)-1 {
				return nil
			}
			tuple.RestElementType = arr
		}
	}
	return tuple
}

// collectRestArgConstraints infers from an argument bound to the rest
// parameter: a spread argument (typed as its array) against the rest array,
// any other against its element type.
func (c *Checker) collectRestArgConstraints(sig *types.Signature, i int, argType types.Type) []TypeParameterConstraint {
	arr, isArray := sig.RestParameterType.(*types.ArrayType)
	spread, known := c.inferSpreadArgs[i]
	if !known {
		// Without the argument nodes an array argument may be a spread.
		_, spread = argType.(*types.ArrayType)
	}
	if !isArray || spread {
		return c.collectConstraintsFromType(sig.RestParameterType, argType)
	}
	savedTop, savedSig := c.inferTopParam, c.inferSig
	c.inferTopParam, c.inferSig = arr.ElementType, sig
	defer func() { c.inferTopParam, c.inferSig = savedTop, savedSig }()
	return c.collectConstraintsFromType(arr.ElementType, argType)
}

// inferGenericFunctionCall attempts to infer type arguments for a generic function call
func (c *Checker) inferGenericFunctionCall(callNode *parser.CallExpression, genericSig *types.Signature) (inferred *types.Signature) {
	carried := c.carriedTypeParams
	c.carriedTypeParams = nil
	defer func() { c.carriedTypeParams = carried }()
	c.withCallOuterSubstitution(genericSig, func() { inferred = c.inferGenericFunctionCallIn(callNode, genericSig) })
	return withCarriedTypeParams(inferred, c.carriedTypeParams)
}

func (c *Checker) inferGenericFunctionCallIn(callNode *parser.CallExpression, genericSig *types.Signature) *types.Signature {
	savedSpreads := c.inferSpreadArgs
	c.inferSpreadArgs = make(map[int]bool, len(callNode.Arguments))
	for i, arg := range callNode.Arguments {
		_, c.inferSpreadArgs[i] = arg.(*parser.SpreadElement)
	}
	defer func() { c.inferSpreadArgs = savedSpreads }()
	debugPrintf("// [Checker Inference] Starting type inference for generic function call\n")
	argContexts := make(map[parser.Expression]types.Type, len(callNode.Arguments))
	defer func() { c.lastArgContexts = argContexts }()

	// === PHASE 0: Check for explicit type arguments ===
	if len(callNode.TypeArguments) > 0 {
		if checkerDebug {
			debugPrintf("// [Checker Inference] Found %d explicit type arguments\n", len(callNode.TypeArguments))
		}

		// Extract type parameters from the signature
		typeParams := c.extractTypeParametersFromSignature(genericSig)

		minTypeArgs := len(typeParams)
		for minTypeArgs > 0 && typeParams[minTypeArgs-1].Default != nil {
			minTypeArgs--
		}
		if n := len(callNode.TypeArguments); n < minTypeArgs || n > len(typeParams) {
			expected := fmt.Sprintf("%d", minTypeArgs)
			if minTypeArgs < len(typeParams) {
				expected = fmt.Sprintf("%d-%d", minTypeArgs, len(typeParams))
			}
			c.addErrorWithCode(callNode.TypeArguments[0], errors.TS2558, fmt.Sprintf("Expected %s type arguments, but got %d.", expected, n))
			// An error call: its arguments are not related to anything.
			erased := make(map[*types.TypeParameter]types.Type, len(typeParams))
			for _, tp := range typeParams {
				erased[tp] = types.Any
			}
			return c.substituteTypeParameters(genericSig, erased)
		}

		// Build solution from explicit type arguments
		solution := make(map[*types.TypeParameter]types.Type)
		for i, typeArgExpr := range callNode.TypeArguments {
			typeArg := c.resolveTypeAnnotation(typeArgExpr)
			if typeArg == nil {
				typeArg = types.Any
			}
			if i < len(typeParams) {
				solution[typeParams[i]] = typeArg
				if checkerDebug {
					debugPrintf("// [Checker Inference] Explicit type argument: %s = %s\n", typeParams[i].Name, typeArg.String())
				}
			}
		}

		c.checkExplicitTypeArgConstraints(typeParams, callNode.TypeArguments, solution)
		// Type parameters left out take their defaults (`f<number>()` of
		// `f<A, B = string>`).
		c.applyTypeParameterDefaults(genericSig, solution)

		// Substitute type parameters to create concrete signature
		inferredSig := c.substituteTypeParameters(genericSig, solution)
		if checkerDebug {
			debugPrintf("// [Checker Inference] Created signature from explicit type args: %s\n", inferredSig.String())
		}

		// Now visit arguments with contextual typing from the concrete signature
		for i, argNode := range callNode.Arguments {
			if i < len(inferredSig.ParameterTypes) {
				paramType := inferredSig.ParameterTypes[i]
				argContexts[argNode] = paramType
				c.visitWithContext(argNode, &ContextualType{
					ExpectedType: paramType,
					IsContextual: true,
					Optional:     i < len(inferredSig.OptionalParams) && inferredSig.OptionalParams[i],
				})
			} else {
				argContexts[argNode] = nil
				c.visit(argNode)
			}
		}

		return inferredSig
	}

	// === PHASE 1: Infer type parameters from non-function arguments ===
	var argTypes []types.Type
	fromReturn := c.returnContextInferences(callNode, genericSig)
	for i, argNode := range callNode.Arguments {
		// Skip function arguments in phase 1
		if c.isLikelyFunctionArgument(argNode, parameterTypeAt(genericSig, i)) {
			argTypes = append(argTypes, nil) // Placeholder
			debugPrintf("// [Checker Inference] Phase 1: Skipping function argument %d\n", i)
			continue
		}

		// Visit non-function arguments without contextual typing to get their natural types
		argContexts[argNode] = nil
		var context types.Type
		if param := parameterTypeAt(genericSig, i); len(fromReturn) > 0 && param != nil && takesReturnContext(argNode) {
			if context = c.substituteTypes(param, fromReturn); context == param {
				context = nil
			}
		}
		if context != nil {
			c.visitWithContext(argNode, &ContextualType{ExpectedType: context, IsContextual: true, OfParameter: true})
			if t := argNode.GetComputedType(); t != nil {
				argNode.SetComputedType(c.keepContextLiterals(t, context, 0))
			}
		} else if lit, ok := argNode.(*parser.ArrayLiteral); ok && i < len(genericSig.ParameterTypes) && mappedOverParameter(genericSig.ParameterTypes[i]) != nil {
			// What maps over a type parameter may be a tuple.
			c.checkTupleHintedLiteral(lit)
		} else if tp, ok := parameterTypeAt(genericSig, i).(*types.TypeParameterType); ok && isArrayLiteralNode(argNode) {
			// An array literal for a tuple-constrained type parameter is a
			// tuple (see visitWithContext).
			c.visitWithContext(argNode, &ContextualType{ExpectedType: tp, IsContextual: true})
		} else if param := parameterTypeAt(genericSig, i); isArrayLiteralNode(argNode) && (isArrayContext(param) || iterableElementContext(param) != nil) {
			// `["a", 1]` for a [K, V] is a tuple of its own elements, and
			// `["a"]` for a K[] keeps the literal where K's constraint does.
			c.visitWithContext(argNode, &ContextualType{ExpectedType: contextArray(param), IsContextual: true, OfParameter: true})
		} else if param := parameterTypeAt(genericSig, i); takesPairContext(argNode, param) {
			// The callback in `new Map(xs.map(x => [x.id, x]))` returns a pair.
			c.visitWithContext(argNode, &ContextualType{ExpectedType: param, IsContextual: true, OfParameter: true})
		} else if param := parameterTypeAt(genericSig, i); (isTemplateExpression(argNode) || isConstAssertion(argNode)) && param != nil {
			// Its context says whether a template is more than a string, and
			// whether an array `as const` is readonly.
			c.visitWithContext(argNode, &ContextualType{ExpectedType: param, IsContextual: true})
		} else {
			c.visit(argNode)
		}
		argType := argNode.GetComputedType()
		if argType == nil {
			argType = types.Any
		}
		if spreadElement, isSpread := argNode.(*parser.SpreadElement); isSpread && c.isSpreadableIterableType(argType) {
			argType = &types.ArrayType{ElementType: c.getSpreadElementType(argType)}
			spreadElement.SetComputedType(argType)
		}
		argType = c.memberLiteral(argNode, c.inConstContext(argNode, argType, parameterTypeAt(genericSig, i)))
		if lit, ok := argNode.(*parser.ArrayLiteral); ok && len(lit.Elements) == 0 && c.strictNullChecks && takesElements(parameterTypeAt(genericSig, i)) {
			if arr, ok := argType.(*types.ArrayType); ok && (arr.ElementType == types.Unknown || isBareTypeParameter(arr.ElementType)) {
				argType = &types.ArrayType{ElementType: types.Never} // any other candidate is wider
			}
		}
		argTypes = append(argTypes, argType)
		if checkerDebug {
			debugPrintf("// [Checker Inference] Phase 1: Argument %d type: %s\n", i, argType.String())
		}
	}

	// Collect constraints from non-function arguments only, and from the
	// members of deferred object literals that are not context-sensitive.
	// The written parameter types of a function count as well when a
	// context-sensitive argument is waiting for what they infer.
	sensitive := slices.ContainsFunc(callNode.Arguments, func(arg parser.Expression) bool { return c.isContextSensitive(arg, 0) })
	phase1Types := slices.Clone(argTypes)
	cut := len(c.cutLiterals)
	for i, argNode := range callNode.Arguments {
		if argTypes[i] != nil {
			continue
		}
		if isObjectOrArrayLiteral(argNode) {
			phase1Types[i] = c.partialLiteralType(argNode, parameterTypeAt(genericSig, i))
		} else if fn, ok := parameterTypeAt(genericSig, i).(*types.ObjectType); ok && sensitive && len(fn.CallSigs()) > 0 {
			// (A bare `T` would be inferred as this type without a result.)
			phase1Types[i] = c.writtenParametersType(argNode)
		}
	}
	savedSensitive := c.inferSensitive
	c.inferSensitive = sensitive
	constraints, partialSolution := c.inferFromGenericArguments(genericSig, argTypes, phase1Types, fromReturn)
	c.inferSensitive, c.cutLiterals = savedSensitive, c.cutLiterals[:cut]
	if checkerDebug {
		debugPrintf("// [Checker Inference] Phase 1: Solved %d type parameter bindings\n", len(partialSolution))
	}

	// What the parameters of the context-sensitive arguments fix.
	fixed := map[*types.TypeParameter]types.Type{}

	// === PHASE 2: Re-visit function arguments with inferred types ===
	if len(partialSolution) > 0 {
		// Create partially instantiated signature for contextual typing
		// Only the parameter types give the remaining arguments context;
		// substituting the return type too (a whole router type) is waste.
		paramsOnly := *genericSig
		paramsOnly.ReturnType = nil
		partialSig := c.substituteTypeParameters(&paramsOnly, partialSolution)
		if checkerDebug {
			debugPrintf("// [Checker Inference] Phase 2: Using partially inferred signature: %s\n", partialSig.String())
		}

		// Re-visit function arguments with better contextual typing
		contextSig := partialSig
		if bounded := c.boundedByInferred(genericSig, partialSolution); bounded != nil {
			contextSig = c.substituteTypeParameters(&paramsOnly, bounded)
		}
		for i, argNode := range callNode.Arguments {
			if argTypes[i] == nil { // This was a function argument skipped in phase 1
				if i < len(partialSig.ParameterTypes) {
					paramType := contextSig.ParameterTypes[i]
					if arrow, isFn := argNode.(*parser.ArrowFunctionLiteral); isFn {
						with := c.withReturnContextInferences(callNode, genericSig, partialSolution, paramType)
						defer c.inferFromArrow(arrow, with != paramType)()
						paramType = with
					}
					if checkerDebug {
						debugPrintf("// [Checker Inference] Phase 2: Re-visiting function argument %d with context: %s\n", i, paramType.String())
					}
					if isArrayLiteralNode(argNode) {
						paramType = c.withReturned(paramType, fromReturn, partialSolution)
					}
					paramType = c.visitInferredArgument(argNode, paramType, genericSig, fixed, fromReturn, i < len(genericSig.OptionalParams) && genericSig.OptionalParams[i])
					argContexts[argNode] = paramType
				} else {
					argContexts[argNode] = nil
					c.visit(argNode)
				}

				argType := argNode.GetComputedType()
				if argType == nil {
					argType = types.Any
				}
				argType = c.inConstContext(argNode, argType, parameterTypeAt(genericSig, i))
				argTypes[i] = argType
				if checkerDebug {
					debugPrintf("// [Checker Inference] Phase 2: Function argument %d type: %s\n", i, argType.String())
				}
			}
		}

		c.inferFromLateGenericArguments(genericSig, argTypes, fromReturn)

		// Collect additional constraints from function arguments if needed
		additionalConstraints := withoutInferred(genericSig, partialSolution, c.collectTypeParameterConstraints(partialSig, argTypes))
		allConstraints := append(constraints, additionalConstraints...)

		// Solve all constraints together. Inferences from the function
		// arguments (context sensitive, checked with the phase 1 solution as
		// context) do not override what the other arguments fixed.
		finalSolution := c.solveTypeParameterConstraints(allConstraints)
		maps.Copy(finalSolution, fixed)
		wider := c.annotatedCallbackInferences(genericSig, callNode.Arguments, argTypes, partialSolution)
		for tp, t := range partialSolution {
			finalSolution[tp] = t
			if w, ok := wider[tp]; ok {
				finalSolution[tp] = w
			}
		}
		if checkerDebug {
			debugPrintf("// [Checker Inference] Phase 2: Final solution with %d type parameter bindings\n", len(finalSolution))
		}

		c.inferFromExpected(callNode, genericSig, finalSolution)
		dropUncarried(genericSig, argTypes, finalSolution)
		c.applyTypeParameterDefaults(genericSig, finalSolution)
		if len(finalSolution) > 0 {
			c.applyTypeParameterConstraints(genericSig, callNode.Arguments, finalSolution)
			c.fallBackToConstraints(finalSolution)
			inferredSig := c.substituteTypeParameters(genericSig, finalSolution)
			if checkerDebug {
				debugPrintf("// [Checker Inference] Created final inferred signature: %s\n", inferredSig.String())
			}
			return inferredSig
		}
	}

	// Fallback: If phase 1 didn't infer anything, try the original approach.
	// A function argument's parameters fix the type parameters they mention:
	// with no inference yet, a constrained one is its constraint.
	ctxParams := genericSig.ParameterTypes
	if fixedToConstraints := constrainedTypeParams(genericSig.TypeParameters); len(fixedToConstraints) > 0 {
		paramsOnly := *genericSig
		paramsOnly.ReturnType = nil
		ctxParams = c.substituteTypeParameters(&paramsOnly, fixedToConstraints).ParameterTypes
	}
	for i, argNode := range callNode.Arguments {
		if argTypes[i] == nil {
			if i < len(genericSig.ParameterTypes) {
				paramType := genericSig.ParameterTypes[i]
				if arrow, isFn := argNode.(*parser.ArrowFunctionLiteral); isFn && i < len(ctxParams) {
					paramType = c.annotatedContext(argNode, genericSig, i, fixed, ctxParams[i])
					with := c.withReturnContextInferences(callNode, genericSig, nil, paramType)
					defer c.inferFromArrow(arrow, with != paramType)()
					paramType = with
				}
				if isArrayLiteralNode(argNode) {
					paramType = c.withReturned(paramType, fromReturn, nil)
				}
				paramType = c.visitInferredArgument(argNode, paramType, genericSig, fixed, fromReturn, i < len(genericSig.OptionalParams) && genericSig.OptionalParams[i])
				argContexts[argNode] = paramType
			} else {
				argContexts[argNode] = nil
				c.visit(argNode)
			}

			argType := argNode.GetComputedType()
			if argType == nil {
				argType = types.Any
			}
			argType = c.inConstContext(argNode, argType, parameterTypeAt(genericSig, i))
			argTypes[i] = argType
		}
	}

	c.inferFromLateGenericArguments(genericSig, argTypes, fromReturn)

	// Final attempt with all arguments
	allConstraints := c.collectTypeParameterConstraints(genericSig, argTypes)
	solution := c.solveTypeParameterConstraints(allConstraints)
	if solution == nil {
		solution = map[*types.TypeParameter]types.Type{}
	}
	maps.Copy(solution, fixed)

	c.inferFromExpected(callNode, genericSig, solution)
	dropUncarried(genericSig, argTypes, solution)
	c.applyTypeParameterDefaults(genericSig, solution)
	c.applyTypeParameterConstraints(genericSig, callNode.Arguments, solution)
	if len(solution) == 0 {
		debugPrintf("// [Checker Inference] No type parameters could be inferred\n")
		return nil // Inference failed
	}

	c.fallBackToConstraints(solution)
	inferredSig := c.substituteTypeParameters(genericSig, solution)
	if checkerDebug {
		debugPrintf("// [Checker Inference] Created fallback inferred signature: %s\n", inferredSig.String())
	}

	return inferredSig
}

// inferFromExpected infers the type parameters of genericSig no argument
// determines from the type the call's result is expected to have.
func (c *Checker) inferFromExpected(callNode *parser.CallExpression, genericSig *types.Signature, solution map[*types.TypeParameter]types.Type) {
	if expected := c.returnContexts[callNode]; expected != nil && expected != types.Any && genericSig.ReturnType != nil {
		// The null and undefined of `let d: null | Deferred<T> = f()`
		// infer nothing; the rest is what the result is matched against.
		if _, isUnion := expected.(*types.UnionType); isUnion {
			if rest := types.RemoveNullUndefined(expected); rest != types.Never {
				expected = rest
			}
		}
		for tp, t := range c.inferFromReturnType(genericSig, expected) {
			// Only the call's own type parameters: an enclosing function's
			// T in `q.catch(...)`'s Promise<T | TResult> is fixed.
			// FIXME: polymorphic `this` (`x = x.self()`) is solved here from
			// the context; tsc takes it from the receiver.
			if tp != types.PolymorphicThis && !slices.Contains(genericSig.TypeParameters, tp) {
				continue
			}
			have, ok := solution[tp]
			if self, isParam := have.(*types.TypeParameterType); isParam && self.Parameter == tp && !c.isTypeParameterInScope(tp) {
				ok = false // a callback typed by it while it was open
			}
			if !ok {
				solution[tp] = t
			}
		}
	}
}

// applyTypeParameterDefaults gives the type parameters of sig that nothing
// inferred their defaults (`konn<C = NoContext>()`), as tsc does.
func (c *Checker) applyTypeParameterDefaults(sig *types.Signature, solution map[*types.TypeParameter]types.Type) {
	// A type parameter with a default inferred as itself (from a callback
	// contextually typed while it was still unsolved: `transform(chunk,
	// controller)` of `new TransformStream({...})`) was not inferred.
	// FIXME: without a default this stays, because an arrow returning into
	// a contextual T reports T as its return type (so `fn: () => T` infers T
	// as T) and code relies on that; tsc infers T from the body instead.
	for _, tp := range sig.TypeParameters {
		if self, ok := solution[tp].(*types.TypeParameterType); ok && self.Parameter == tp && tp.Default != nil {
			// (In the class that declares it, it is a type like any other:
			// `new Box(u)` for a Box<U, R> in a method of Box<T, R = T>.)
			if !c.isTypeParameterInScope(tp) {
				delete(solution, tp)
			}
		}
	}
	// Only the declared parameters: walking the signature for others would
	// expand self-growing generics (Grow<T>'s next(): Grow<Wrap<T>>) forever.
	names := solutionByName(solution)
	for _, tp := range sig.TypeParameters {
		if _, inferred := solution[tp]; inferred {
			continue
		}
		if tp.Default == nil {
			if t := c.uninferredType(tp, sig, names); t != nil {
				names[tp.Name] = t
			}
			continue
		}
		// A default may mention the parameters before it (`<A, B = A[]>`).
		def := c.defaultOf(tp)
		if mentionsParameter(def) {
			def = c.substituteTypes(def, names)
		}
		if !mentionsOneOf(def, sig.TypeParameters) {
			solution[tp], names[tp.Name] = def, def
		}
	}
}

// mentionsOneOf reports whether t refers to any of params.
func mentionsOneOf(t types.Type, params []*types.TypeParameter) bool {
	set := make(map[*types.TypeParameter]types.Type, len(params))
	for _, tp := range params {
		set[tp] = nil
	}
	return types.MentionsAnyTypeParameter(t, set)
}

// inferredFromAny is sig, an overload from which nothing was inferred for the
// call, with its type parameters any if the arguments are, as Object.values(x)
// of an x that is any.
// FIXME: tsc infers unknown. Ours may be any for being a type of the DOM, which
// we do not declare: `Array.from(document.querySelectorAll("a"))`.
func (c *Checker) inferredFromAny(call *parser.CallExpression, sig *types.Signature) *types.Signature {
	if len(call.Arguments) == 0 || slices.ContainsFunc(call.Arguments, func(arg parser.Expression) bool { return arg.GetComputedType() != types.Any }) {
		return sig
	}
	solution := map[*types.TypeParameter]types.Type{}
	for _, tp := range sig.TypeParameters {
		if !c.isTypeParameterInScope(tp) {
			solution[tp] = types.Any
		}
	}
	if len(solution) == 0 {
		return sig
	}
	return c.substituteTypeParameters(sig, solution)
}

// uninferredType is what tsc takes for a type parameter without a default
// that nothing infers: unknown, or its constraint if unknown does not satisfy
// it. nil if the constraint mentions parameters of sig not in known.
func (c *Checker) uninferredType(tp *types.TypeParameter, sig *types.Signature, known map[string]types.Type) types.Type {
	if tp.Constraint == nil {
		return types.Unknown
	}
	// A method of an instantiated generic (Init<object>.create<T extends
	// O<C>>) reads its constraint with C substituted.
	constraint := c.constraintOf(tp)
	if mentionsParameter(constraint) {
		constraint = c.substituteTypes(constraint, known)
	}
	switch {
	case mentionsOneOf(constraint, sig.TypeParameters):
		return nil
	case c.isAssignableWithExpansion(types.Unknown, constraint):
		return types.Unknown
	}
	return constraint
}

// applyTypeParameterConstraints gives the type parameters of sig that
// nothing inferred and that have no default their constraints: tsc infers
// unknown for them, which a constraint it does not satisfy replaces
// (`g<R extends { ctx: any }>(c: R['ctx'])` called as g(1) takes any).
// FIXME: one that the parameters of the arguments args mention stays itself
// where it should be unknown: what such an argument gives is not always
// inferred (a class for a `new () => T`, reverse mapped types in callbacks).
// Null and undefined give nothing, and `{ length: 3 }` for an ArrayLike<T>.
func (c *Checker) applyTypeParameterConstraints(sig *types.Signature, args []parser.Expression, solution map[*types.TypeParameter]types.Type) {
	waits := func(tp *types.TypeParameter) bool {
		for i, p := range sig.ParameterTypes[:min(len(args), len(sig.ParameterTypes))] {
			if args[i] != nil && p != types.Any {
				if t := args[i].GetComputedType(); t == types.Null || t == types.Undefined || lacksElements(t) && takesElements(p) {
					continue
				}
			}
			if p == types.Any || mentionsOneOf(p, []*types.TypeParameter{tp}) {
				return true
			}
		}
		return false
	}
	for _, tp := range sig.TypeParameters {
		if _, inferred := solution[tp]; inferred || tp.Default != nil {
			continue
		}
		constraint := c.uninferredType(tp, sig, solutionByName(solution))
		if constraint == nil || constraint == types.Unknown && waits(tp) {
			continue
		}
		solution[tp] = constraint
	}
}

// How sure an inference is, in the order of tsc's InferencePriority: what a
// parameter type says of T itself comes before the whole T a conditional
// type may end in, and that before the T a mapped type was made from.
const (
	confidenceNakedBranch = 95
	// An argument the parameter's own undefined already accounts for.
	confidenceMatched     = 1
	confidenceHomomorphic = 92
)

// TypeParameterConstraint represents a constraint on a type parameter
type TypeParameterConstraint struct {
	TypeParameter *types.TypeParameter
	InferredType  types.Type
	Confidence    int // Higher = more confident
	Combine       bool
	// Rest marks the tuple of a callback's parameters, inferred for the type
	// of a rest parameter: `(...a: A) => R` against `(x: number) => R`.
	Rest bool
	// Contra marks a candidate from the parameter of a function.
	Contra bool
}

type constraintTypePair struct {
	param types.Type
	arg   types.Type
}

// collectTypeParameterConstraints analyzes arguments to build constraints for type parameters
func (c *Checker) collectTypeParameterConstraints(sig *types.Signature, argTypes []types.Type) []TypeParameterConstraint {
	var constraints []TypeParameterConstraint
	if sig.ThisType != nil && c.callReceiver != nil {
		constraints = append(constraints, c.collectConstraintsFromType(sig.ThisType, c.callReceiver)...)
	}

	defer c.noteRestArity(sig, argTypes)()

	// For each parameter, if it contains type parameters, create constraints based on the argument type
	for i, paramType := range sig.ParameterTypes {
		if i >= len(argTypes) {
			break // No more arguments
		}
		argType, matched := c.forOptionalParameter(sig, i, argTypes[i])

		// Collect constraints from this parameter-argument pair
		savedTop, savedSig := c.inferTopParam, c.inferSig
		c.inferTopParam, c.inferSig = paramType, sig
		paramConstraints := c.collectConstraintsFromType(paramType, argType)
		c.inferTopParam, c.inferSig = savedTop, savedSig
		for j := range paramConstraints {
			if matched {
				paramConstraints[j].Confidence = min(paramConstraints[j].Confidence, confidenceMatched)
			}
		}
		constraints = append(constraints, paramConstraints...)
	}

	if sig.RestParameterType != nil {
		if tuple := c.restArgsTuple(sig, argTypes); tuple != nil {
			// `...l: T`: T is the arguments' tuple (tsc's [R<1>, R<2>]).
			return append(constraints, c.collectConstraintsFromType(sig.RestParameterType, tuple)...)
		}
		for i := len(sig.ParameterTypes); i < len(argTypes); i++ {
			if argTypes[i] == nil {
				continue
			}
			constraints = append(constraints, c.collectRestArgConstraints(sig, i, argTypes[i])...)
		}
	}

	return constraints
}

// forOptionalParameter is what an argument of type arg says about the type
// of sig's i-th parameter. An optional `x?: T` is a T | undefined, so the
// undefined of arg says nothing about T. matched reports that nothing else is
// left: T is then arg only if no other argument infers it.
func (c *Checker) forOptionalParameter(sig *types.Signature, i int, arg types.Type) (rest types.Type, matched bool) {
	if !c.strictNullChecks || i >= len(sig.OptionalParams) || !sig.OptionalParams[i] {
		return arg, false
	}
	if u, ok := arg.(*types.UnionType); ok && u.ContainsType(types.Undefined) {
		return types.NewUnionType(slices.DeleteFunc(slices.Clone(u.Types), func(m types.Type) bool { return m == types.Undefined })...), false
	}
	return arg, arg == types.Undefined
}

// isNumericValue checks if a vm.Value represents a numeric type
func isNumericValue(value vm.Value) bool {
	valueType := value.Type()
	switch valueType {
	case vm.TypeFloatNumber, vm.TypeIntegerNumber, vm.TypeBigInt:
		return true
	default:
		return false
	}
}

// shouldWidenForAccumulator determines if a type parameter should be widened for accumulator patterns
func shouldWidenForAccumulator(typeParamName string, argType types.Type) bool {
	// Common accumulator type parameter names that should be widened
	accumulatorNames := []string{"TResult", "TAcc", "TAccumulator", "TReduce"}

	for _, name := range accumulatorNames {
		if typeParamName == name {
			// Only widen if the argument type has literal types that can be widened
			switch objType := argType.(type) {
			case *types.ObjectType:
				// Check if any properties have literal types that would benefit from widening
				for _, __name := range types.SortedPropertyNames(objType.Props()) {
					propType := objType.Props()[__name]
					if literalType, isLiteral := propType.(*types.LiteralType); isLiteral {
						// Check if it's a numeric literal using vm.Value type
						if isNumericValue(literalType.Value) {
							return true
						}
					}
				}
			case *types.LiteralType:
				// Direct literal type
				if isNumericValue(argType.(*types.LiteralType).Value) {
					return true
				}
			}
		}
	}
	return false
}

// collectConstraintsFromType recursively collects constraints by matching parameter and argument types
func (c *Checker) collectConstraintsFromType(paramType, argType types.Type) []TypeParameterConstraint {
	return c.collectConstraintsFromTypeSeen(paramType, types.Unwrap(argType), make(map[constraintTypePair]bool))
}

// maxInferNesting is how deep one generic's instantiations may nest on each
// side of collectConstraintsFromTypeSeen; maxInferWalkDepth bounds the walk.
const (
	maxInferNesting   = 3
	maxInferWalkDepth = 100
)

// aliasReferenceIsTypeAlias reports whether ref names a generic type alias
// whose body is not an object type.
func (c *Checker) aliasReferenceIsTypeAlias(ref *types.GenericTypeAliasForwardReference) bool {
	t, ok := c.env.ResolveType(ref.AliasName)
	if ref.Scope != nil {
		t, ok = ref.Scope(ref.AliasName)
	}
	g, isGeneric := t.(*types.GenericType)
	if !ok || !isGeneric {
		return false
	}
	_, isObject := g.Body.(*types.ObjectType)
	return !isObject
}

// aliasReferenceNames reports whether ref names generic.
func (c *Checker) aliasReferenceNames(ref *types.GenericTypeAliasForwardReference, generic *types.GenericType) bool {
	if ref.Scope != nil {
		if t, ok := ref.Scope(ref.AliasName); ok {
			return t == types.Type(generic)
		}
	}
	t, ok := c.env.ResolveType(ref.AliasName)
	return ok && t == types.Type(generic)
}

// inferMayMention reports whether t may mention a type parameter of the
// signature being inferred; true when no signature is known.
func (c *Checker) inferMayMention(t types.Type) bool {
	sig := c.inferSig
	if sig == nil || len(sig.TypeParameters) == 0 {
		return true
	}
	if c.inferMentions == nil {
		c.inferMentions = map[*types.Signature]map[types.Type]bool{}
	}
	cache := c.inferMentions[sig]
	if cache == nil {
		cache = map[types.Type]bool{}
		c.inferMentions[sig] = cache
	}
	if m, ok := cache[t]; ok {
		return m
	}
	names := make(map[string]types.Type, len(sig.TypeParameters))
	for _, tp := range sig.TypeParameters {
		names[tp.Name] = &types.TypeParameterType{Parameter: tp}
	}
	m, _ := c.objectMayMention(t, names)
	cache[t] = m
	return m
}

func (c *Checker) collectConstraintsFromTypeSeen(paramType, argType types.Type, seen map[constraintTypePair]bool) []TypeParameterConstraint {
	var constraints []TypeParameterConstraint
	if paramType == nil || argType == nil {
		return constraints
	}
	pair := constraintTypePair{param: paramType, arg: argType}
	if seen[pair] {
		return constraints
	}
	seen[pair] = true
	// Nothing to infer from a parameter type that cannot mention the
	// signature's type parameters (tsc's couldContainTypeVariables): walking
	// it against a large argument (fastify's request types) only
	// materializes their instantiations.
	if _, isObj := paramType.(*types.ObjectType); isObj && !c.inferMayMention(paramType) {
		return constraints
	}
	// A mapped type over known names is an object type: { [K in "a" | "b"]:
	// Handler<K, number> } infers the R of { [K in "a" | "b"]: Handler<K, R> }.
	// So is one over string, number or symbol (a Record<string, number>), with
	// index signatures.
	if mt, ok := argType.(*types.MappedType); ok && mt.ConstraintType != nil &&
		(isLiteralLike(mt.ConstraintType) || isObjectTypeCandidate(paramType) && isPrimitiveSupertype(mt.ConstraintType)) {
		argType = c.expandConcreteMapped(mt)
	}
	if pObj, isObj := paramType.(*types.ObjectType); isObj && len(pObj.IndexSigs()) > 0 {
		switch at := argType.(type) {
		case *types.EnumType:
			argType = at.AsObject()
		case *types.MappedType, *types.IntersectionType:
			// Its members may be index signatures too ({ [K in keyof T]:
			// X } of a Record).
			if !c.typeContainsTypeParameter(at) {
				if obj, ok := c.structuralObject(at); ok && len(obj.IndexSigs()) > 0 {
					argType = obj
				}
			}
		}
	}
	// Recursive generics lead the walk to ever deeper instantiations
	// (Grow<A>'s next(): Grow<Wrap<A>> against an argument's). Like tsc's
	// isDeeplyNestedType, stop once one generic's instantiations nest several
	// levels deep on both sides, and in any case past a depth no real type
	// reaches.
	if c.inferNesting == nil {
		c.inferNesting = map[*types.GenericType]int{}
	}
	if c.inferWalkDepth >= maxInferWalkDepth {
		return constraints
	}
	c.inferWalkDepth++
	defer func() { c.inferWalkDepth-- }()
	// A generic named before it was declared (or imported from a module in
	// an import cycle that had not declared it yet) infers from an
	// instantiation of that generic argument by argument: getErrorShape's
	// `config: RootConfig<TRoot>` against a RootConfig<any>.
	if ref, ok := paramType.(*types.GenericTypeAliasForwardReference); ok {
		// Two references to one alias infer argument by argument.
		if aRef, ok := argType.(*types.GenericTypeAliasForwardReference); ok && aRef.AliasName == ref.AliasName &&
			len(aRef.TypeArguments) == len(ref.TypeArguments) {
			for i, pa := range ref.TypeArguments {
				constraints = append(constraints, c.collectConstraintsFromTypeSeen(pa, aRef.TypeArguments[i], seen)...)
			}
			return constraints
		}
		if aObj, ok := argType.(*types.ObjectType); ok && aObj.Instantiates != nil && len(aObj.GenericArgs) == len(ref.TypeArguments) &&
			c.aliasReferenceNames(ref, aObj.Instantiates) {
			for i, pa := range ref.TypeArguments {
				constraints = append(constraints, c.collectConstraintsFromTypeSeen(pa, aObj.GenericArgs[i], seen)...)
			}
			return constraints
		}
		// A type alias infers through its instantiation:
		// `inferRouterContext<TRouter>` is TRouter['_def']['_config']['$types']['ctx'].
		// (Interfaces are left alone: their instances relate member by
		// member, and instantiating every one of zod's is costly.)
		if c.aliasReferenceIsTypeAlias(ref) {
			if inst := c.instantiateAliasReference(ref); inst != nil && inst != paramType {
				return c.collectConstraintsFromTypeSeen(inst, argType, seen)
			}
		}
	}
	// A generic class named in its own body is still a reference:
	// `flatMap<U>(f: (v: T) => Option<U>): Option<U>` of class Option<T>.
	if ref, ok := paramType.(*types.ParameterizedForwardReferenceType); ok {
		if aRef, ok := argType.(*types.ParameterizedForwardReferenceType); ok && aRef.ClassName == ref.ClassName &&
			len(aRef.TypeArguments) == len(ref.TypeArguments) {
			for i, pa := range ref.TypeArguments {
				constraints = append(constraints, c.collectConstraintsFromTypeSeen(pa, aRef.TypeArguments[i], seen)...)
			}
			return constraints
		}
		if inst, ok := c.resolveParameterizedForwardReference(ref).(*types.ObjectType); ok {
			return c.collectConstraintsFromTypeSeen(inst, argType, seen)
		}
	}
	pObj, _ := paramType.(*types.ObjectType)
	aObj, _ := argType.(*types.ObjectType)
	if pObj != nil && aObj != nil && pObj.Instantiates != nil && aObj.Instantiates != nil {
		pg, ag := pObj.Instantiates, aObj.Instantiates
		if c.inferNesting[pg] >= maxInferNesting && c.inferNesting[ag] >= maxInferNesting {
			return constraints
		}
		c.inferNesting[pg]++
		c.inferNesting[ag]++
		defer func() {
			c.inferNesting[pg]--
			c.inferNesting[ag]--
		}()
	}

	// Built-in generic interfaces stay lazily instantiated: two references
	// to one generic infer argument by argument (Promise<T> from
	// Promise<number>), others through their instantiated bodies
	// (ReadableWritablePair<T, R> from a TransformStream<I, O>).
	pInst, pIsInst := paramType.(*types.InstantiatedType)
	aInst, aIsInst := argType.(*types.InstantiatedType)
	if pIsInst && aIsInst && pInst.Generic == aInst.Generic && len(pInst.TypeArguments) == len(aInst.TypeArguments) {
		for i, pArg := range pInst.TypeArguments {
			constraints = append(constraints, c.collectConstraintsFromTypeSeen(pArg, aInst.TypeArguments[i], seen)...)
		}
		return constraints
	}
	// So does a reference against an instance already expanded from the
	// same generic (an async callback's Promise<number> against T |
	// Promise<T>), named by its generic arguments.
	if pIsInst && aObj != nil && len(aObj.GenericArgs) == len(pInst.TypeArguments) &&
		aObj.Instantiates == pInst.Generic {
		for i, pArg := range pInst.TypeArguments {
			constraints = append(constraints, c.collectConstraintsFromTypeSeen(pArg, aObj.GenericArgs[i], seen)...)
		}
		return constraints
	}
	if u, ok := argType.(*types.UnionType); ok && c.inferringReturn && (pIsInst || isObjectTypeCandidate(paramType)) {
		// Each member of the union infers to an object type.
		for _, m := range u.Types {
			constraints = append(constraints, c.collectConstraintsFromTypeSeen(paramType, m, seen)...)
		}
		return constraints
	}
	if pIsInst || aIsInst {
		if pIsInst {
			if body := c.rel.InstanceOf(pInst); body != nil {
				paramType = body
			}
		}
		if aIsInst {
			if body := c.rel.InstanceOf(aInst); body != nil {
				argType = body
			}
		}
		return append(constraints, c.collectConstraintsFromTypeSeen(paramType, argType, seen)...)
	}

	// Readonly arrays and tuples infer through their element structure:
	// `[A[], B[]]` against `readonly [T1[], T2[]]`.
	if ro, ok := paramType.(*types.ReadonlyType); ok && types.IsReadonlyArrayLike(ro) {
		return c.collectConstraintsFromTypeSeen(ro.InnerType, stripReadonlyArrays(argType), seen)
	}
	if _, isTP := paramType.(*types.TypeParameterType); !isTP && types.IsReadonlyArrayLike(argType) {
		return c.collectConstraintsFromTypeSeen(paramType, stripReadonlyArrays(argType), seen)
	}

	// A type predicate infers from the tested type of a matching predicate
	// (tsc's inferFromSignature: `x is S` against `x is number`).
	if pPred, ok := paramType.(*types.TypePredicateType); ok {
		if aPred, ok := argType.(*types.TypePredicateType); ok {
			return c.collectConstraintsFromTypeSeen(pPred.Type, aPred.Type, seen)
		}
		return constraints
	}

	// A generic method (Promise's then) infers through its signature.
	if pg, ok := paramType.(*types.GenericType); ok && pg.InstanceType == nil {
		if ag, ok := argType.(*types.GenericType); ok && ag.InstanceType == nil {
			argType = ag.Body
		}
		if body, ok := pg.Body.(*types.ObjectType); ok && body.IsCallable() {
			return append(constraints, c.collectConstraintsFromTypeSeen(body, argType, seen)...)
		}
	}

	if union, ok := argType.(*types.UnionType); ok && !c.inferContra {
		// FIXME: the parameter of a callback gives candidates of its own,
		// which are intersected (tsc's contraCandidates).
		switch paramType.(type) {
		case *types.ObjectType, *types.ArrayType, *types.TupleType:
			// Each member of a union infers on its own.
			for _, member := range union.Types {
				constraints = append(constraints, c.collectConstraintsFromTypeSeen(paramType, member, seen)...)
			}
			return constraints
		}
	}

	if slices.Contains(c.cutLiterals, argType) {
		switch paramType.(type) {
		case *types.TypeParameterType, *types.MappedType:
			return constraints // it is the type of the whole literal that counts
		}
	}

	switch pType := paramType.(type) {
	case *types.TypeParameterType:
		// Direct constraint: T should be inferred as argType
		// TypeScript widens literal types when inferring type arguments by default
		// e.g., createSignal(0) should infer T = number, not T = 0
		// Use DeeplyWidenType to also widen object literal properties
		// e.g., { count: 0 } should infer T = { count: number }, not T = { count: 0 }
		inferredType := c.widenCandidate(argType, pType.Parameter)
		keepsLiteral := false
		if pType.Parameter.Const {
			inferredType, keepsLiteral = argType, true
		}
		lit, isLit := argType.(*types.LiteralType)
		if isLit && (lit.Regular || pType.Parameter.Const || c.inferringReturn || hasPrimitiveConstraint(pType.Parameter.Constraint)) {
			// `T extends string` / `K extends keyof O` keep the literal
			// ("a"), as tsc does for a primitive-constrained parameter.
			inferredType = argType
			if pType.Parameter.Const || hasPrimitiveConstraint(pType.Parameter.Constraint) {
				inferredType = regularLiteral(argType)
			}
			keepsLiteral = true
		} else if !isLit && isLiteralLike(argType) && hasPrimitiveConstraint(pType.Parameter.Constraint) {
			inferredType = argType // Enum.A, or a union of literals
			if member, ok := argType.(*types.EnumMemberType); ok {
				inferredType = member.AsDeclared()
			}
			keepsLiteral = true
		} else if member, ok := argType.(*types.EnumMemberType); ok && c.inferSig != nil && (!member.Fresh || c.keepsLiteralCandidate(pType.Parameter, paramType)) {
			inferredType = argType
			keepsLiteral = true
		} else if u, isUnion := argType.(*types.UnionType); isUnion && isLiteralLike(u) && inferredType.Equals(argType) {
			keepsLiteral = true // not the literals of an expression
		} else if isLit && c.inferSig != nil && c.keepsLiteralCandidate(pType.Parameter, paramType) {
			inferredType = argType
			keepsLiteral = true
			if paramType == c.inferTopParam && !c.isWideningLiteral(argType) {
				inferredType = c.wideningLiteral(argType)
			}
		}
		if argTP, argIsTP := argType.(*types.TypeParameterType); argIsTP && argTP.Parameter != nil &&
			(c.inferringReturn || argTP.Parameter.Constraint != nil && argTP.Parameter.Constraint != types.Any) {
			// A type parameter infers as itself, not as its constraint
			// (`T extends {..}`, `list.slice()` is `T[]`).
			// FIXME: an unconstrained one too, but an arrow whose contextual
			// type waits for the T of the call returns that T (see
			// applyTypeParameterDefaults).
			inferredType = argType
		}
		if checkerDebug {
			debugPrintf("// [Checker Constraints] Widening type for %s: %s -> %s\n",
				pType.Parameter.Name, argType.String(), inferredType.String())
		}

		constraints = append(constraints, TypeParameterConstraint{
			TypeParameter: pType.Parameter,
			InferredType:  inferredType,
			Confidence:    100, // High confidence for direct matches
			Combine:       keepsLiteral,
			Contra:        c.inferContra,
		})
		if checkerDebug {
			debugPrintf("// [Checker Constraints] Direct constraint: %s = %s\n", pType.Parameter.Name, inferredType.String())
		}

	case *types.TemplateLiteralType:
		// `${T}px` against "10px": the text T stands for, kept a literal.
		matches, _ := c.inferTemplateHoles(argType, pType)
		for i, hole := range templateHoles(pType) {
			if matches == nil {
				break
			}
			tp, ok := hole.(*types.TypeParameterType)
			if !ok || tp.Parameter == nil {
				constraints = append(constraints, c.collectConstraintsFromTypeSeen(hole, matches[i], seen)...)
				continue
			}
			constraints = append(constraints, TypeParameterConstraint{
				TypeParameter: tp.Parameter,
				InferredType:  c.templateHoleCandidate(matches[i], c.constraintOf(tp.Parameter)),
				Confidence:    100,
				Combine:       true,
			})
		}

	case *types.ArrayType:
		if base := types.ArrayHeritage(argType); base != nil {
			argType = types.ReadonlyInner(base)
		}
		// Array<T> matched against Array<U> or U[]
		if aType, isArray := argType.(*types.ArrayType); isArray && aType.ElementType != types.Unknown {
			// Recurse into element types (an empty literal `[]` carries no
			// candidates: it is never[] and so never constrains T)
			elemConstraints := c.collectConstraintsFromTypeSeen(pType.ElementType, aType.ElementType, seen)
			constraints = append(constraints, elemConstraints...)
		} else if aTuple, isTuple := argType.(*types.TupleType); isTuple && len(aTuple.ElementTypes)+len(aTuple.Variadic) > 0 {
			// A tuple gives the type of reading any of its elements.
			constraints = append(constraints, c.collectConstraintsFromTypeSeen(pType.ElementType, c.getSpreadElementType(aTuple), seen)...)
		} else if c.inferringReturn {
			// `U[]` wanted as an Iterable<X>
			if elem := iterableElementContext(argType); elem != nil {
				constraints = append(constraints, c.collectConstraintsFromTypeSeen(pType.ElementType, elem, seen)...)
			}
		}

	case *types.TupleType:
		// Tuple [A, B, C] matched against tuple [X, Y, Z]
		if aTuple, isTuple := argType.(*types.TupleType); isTuple {
			if pairs := c.variadicPairs(pType, aTuple); pairs != nil {
				for _, p := range pairs {
					constraints = append(constraints, c.collectConstraintsFromTypeSeen(p[0], p[1], seen)...)
				}
				return constraints
			}
			if pType.Variadic != nil {
				return constraints // which spread takes what is not known
			}
			// Match element-by-element
			minLen := len(pType.ElementTypes)
			if len(aTuple.ElementTypes) < minLen {
				minLen = len(aTuple.ElementTypes)
			}
			for i := 0; i < minLen; i++ {
				elemConstraints := c.collectConstraintsFromTypeSeen(pType.ElementTypes[i], aTuple.ElementTypes[i], seen)
				constraints = append(constraints, elemConstraints...)
			}
			// Handle rest element type if present
			if pType.RestElementType != nil && aTuple.RestElementType != nil {
				restConstraints := c.collectConstraintsFromTypeSeen(pType.RestElementType, aTuple.RestElementType, seen)
				constraints = append(constraints, restConstraints...)
			}
			if rest, ok := pType.RestElementType.(*types.ArrayType); ok && len(pType.Trailing) == 0 {
				// The rest takes the remaining elements as one array.
				if left := aTuple.ElementTypes[minLen:]; len(left) > 0 {
					constraints = append(constraints, c.collectConstraintsFromTypeSeen(rest.ElementType, types.NewUnionType(left...), seen)...)
				}
			}
		}

	case *types.ObjectType:
		if base := types.ArrayHeritage(argType); base != nil && len(pType.IndexSigs()) > 0 {
			argType = types.ReadonlyInner(base) // an ArrayLike<T>
		}
		if element := types.ElementOf(argType); element != nil && !pType.IsCallable() {
			return append(constraints, c.inferFromElements(pType, argType, element, seen)...)
		}
		if inter, ok := argType.(*types.IntersectionType); ok && !pType.IsCallable() {
			for _, m := range inter.Types {
				if element := types.ElementOf(m); element != nil {
					return append(constraints, c.inferFromElements(pType, m, element, seen)...)
				}
			}
		}
		// Two instantiations of one closed generic infer from their type
		// arguments, as tsc does for two references to one type: their
		// members are the generic's with those arguments, and walking them
		// follows `next(): Grow<Wrap<T>>` to ever deeper instantiations.
		if aType, isObject := argType.(*types.ObjectType); isObject &&
			(pType.ClosedInstance && aType.ClosedInstance || pType.Instantiates != nil && c.libGeneric(pType.Instantiates)) &&
			pType.Instantiates == aType.Instantiates && len(pType.GenericArgs) == len(aType.GenericArgs) {
			for i, pa := range pType.GenericArgs {
				constraints = append(constraints, c.collectConstraintsFromTypeSeen(pa, aType.GenericArgs[i], seen)...)
			}
			return constraints
		}
		// Handle function types: (T) => U matched against (A) => B
		if aType, isObject := argType.(*types.ObjectType); isObject {
			// Check if both are function types (have call signatures)
			sigPairs := [][2][]*types.Signature{
				{pType.CallSigs(), aType.CallSigs()},
				{pType.ConstructSigs(), aType.ConstructSigs()},
			}
			for _, pair := range sigPairs {
				if len(pair[0]) == 0 || len(pair[1]) == 0 {
					continue
				}
				// Compare the first signature (most common case)
				pSig := pair[0][0]
				aSig := pair[1][0]

				// Collect constraints from parameter types (contravariant).
				// Those past the function's own are its rest parameter's.
				expanded := withTupleRestExpanded(aSig)
				c.inferContra = !c.inferContra
				for i, p := range pSig.ParameterTypes {
					a := parameterTypeAt(expanded, i)
					if a == nil {
						break
					}
					constraints = append(constraints, c.collectConstraintsFromTypeSeen(p, a, seen)...)
				}
				c.inferContra = !c.inferContra
				// `(...a: A) => R` against `(x: number, y: string) => R`: A is
				// the tuple of the parameters left for it.
				constraints = append(constraints, c.restConstraints(pSig, aSig, seen)...)

				// Collect constraints from return type (covariant)
				if pSig.ReturnType != nil && aSig.ReturnType != nil {
					returned := aSig.ReturnType
					if !c.isWideningLiteral(returned) {
						returned = regularLiteral(returned) // declared
					}
					returnConstraints := c.collectConstraintsFromTypeSeen(pSig.ReturnType, returned, seen)
					constraints = append(constraints, returnConstraints...)
				}
			}

			// Also handle regular object types with properties that may contain type parameters
			// e.g., { value: T } matched against { value: "hello" } should infer T = string
			if len(pType.Props()) > 0 {
				// Members inherited from base types (e.g. a generic base class) count too
				argEffectiveProps := aType.GetEffectiveProperties()
				for _, propName := range types.SortedPropertyNames(pType.Props()) {
					paramPropType := pType.Props()[propName]
					if argPropType, exists := argEffectiveProps[propName]; exists {
						propConstraints := c.collectConstraintsFromTypeSeen(paramPropType, argPropType, seen)
						constraints = append(constraints, propConstraints...)
					}
				}
			}

			if len(pType.IndexSigs()) > 0 {
				for _, idxSig := range pType.IndexSigs() {
					if idxSig == nil || idxSig.ValueType == nil {
						continue
					}

					for _, propName := range types.SortedPropertyNames(aType.Props()) {
						argPropType := aType.Props()[propName]
						if propertyMatchesIndexSignatureKey(propName, idxSig.KeyType) {
							propConstraints := c.collectConstraintsFromTypeSeen(idxSig.ValueType, argPropType, seen)
							markConstraintsCombine(propConstraints)
							constraints = append(constraints, propConstraints...)
						}
					}

					for _, argIdxSig := range aType.IndexSigs() {
						if argIdxSig == nil || argIdxSig.ValueType == nil {
							continue
						}
						if indexSignatureKeysOverlap(idxSig.KeyType, argIdxSig.KeyType) {
							indexConstraints := c.collectConstraintsFromTypeSeen(idxSig.ValueType, argIdxSig.ValueType, seen)
							markConstraintsCombine(indexConstraints)
							constraints = append(constraints, indexConstraints...)
						}
					}
				}
			}
		}

	case *types.MappedType:
		if union, ok := argType.(*types.UnionType); ok && mappedOverParameter(pType) != nil {
			for _, m := range union.Types {
				if con, ok := c.reverseMappedConstraint(pType, m); ok {
					constraints = append(constraints, con)
				}
			}
			break
		}
		// `{ [K in keyof T]: X }` infers T itself (see reverseMappedConstraint).
		if con, ok := c.reverseMappedConstraint(pType, argType); ok {
			constraints = append(constraints, con)
			break
		}
		// Over a key set fixed already (Pick<Router<TRoot, TRecord>, '_def'>)
		// the mapped type is an object type, inferred member by member.
		if pType.ConstraintType != nil && !c.typeContainsTypeParameter(pType.ConstraintType) {
			if _, isObject := argType.(*types.ObjectType); isObject {
				if expanded, ok := c.expandMappedType(pType).(*types.ObjectType); ok {
					return append(constraints, c.collectConstraintsFromTypeSeen(expanded, argType, seen)...)
				}
			}
		}
		if pType.NameType != nil {
			break // renamed keys do not tell what K is
		}

		// Handle mapped types like { [P in K]: V } (e.g., Record<K, V>)
		// When matching against an object literal, infer K from keys and V from values
		if aType, isObject := argType.(*types.ObjectType); isObject {
			debugPrintf("// [Checker Constraints] Matching MappedType against ObjectType\n")
			debugPrintf("// [Checker Constraints] MappedType.ConstraintType: %v\n", pType.ConstraintType)
			debugPrintf("// [Checker Constraints] MappedType.ValueType: %v\n", pType.ValueType)

			// Collect keys from the object literal to infer K
			if constraintTypeParam, isTypeParam := pType.ConstraintType.(*types.TypeParameterType); isTypeParam {
				var keyTypes []types.Type
				for _, propName := range types.SortedPropertyNames(aType.Props()) {
					keyTypes = append(keyTypes, aType.KeyType(propName))
				}
				if len(keyTypes) > 0 {
					var inferredKeyType types.Type
					if len(keyTypes) == 1 {
						inferredKeyType = keyTypes[0]
					} else {
						inferredKeyType = types.NewUnionType(keyTypes...)
					}
					constraints = append(constraints, TypeParameterConstraint{
						TypeParameter: constraintTypeParam.Parameter,
						InferredType:  inferredKeyType,
						Confidence:    90, // Slightly lower confidence for mapped type inference
						Combine:       true,
					})
					if checkerDebug {
						debugPrintf("// [Checker Constraints] Mapped type key constraint: %s = %s\n",
							constraintTypeParam.Parameter.Name, inferredKeyType.String())
					}
				}
			}

			// Collect constraints from values - recursively handle complex value types
			// This handles cases like { [P in K]: [B, C] } where B and C need to be inferred
			for _, __name := range types.SortedPropertyNames(aType.Props()) {
				propType := aType.Props()[__name]
				valueConstraints := c.collectConstraintsFromTypeSeen(pType.ValueType, propType, seen)
				constraints = append(constraints, valueConstraints...)
			}
		}

	case *types.IntersectionType:
		// Infer to every member of an intersection, as tsc does
		// (`IntrinsicAttributes & { items: T[] }`).
		// FIXME: against an intersection argument ({ id } &
		// TRPCResultMessage<unknown>) tsc infers from the matching member;
		// doing so here makes partial solutions where TResponse of
		// nodeHTTPRequestHandler's createContext callback is not inferred.
		for _, memberType := range pType.Types {
			constraints = append(constraints, c.collectConstraintsFromTypeSeen(memberType, argType, seen)...)
		}

	case *types.GenericTypeAliasForwardReference:
		// Awaited<T> is a conditional type that ends in T.
		if pType.AliasName == "Awaited" && len(pType.TypeArguments) == 1 {
			if a, ok := argType.(*types.GenericTypeAliasForwardReference); ok && a.AliasName == "Awaited" && len(a.TypeArguments) == 1 {
				argType = a.TypeArguments[0]
			}
			constraints = append(constraints, c.collectConstraintsFromTypeSeen(pType.TypeArguments[0], argType, seen)...)
		}

	case *types.ConditionalType:
		// A conditional still waiting for its type parameters is inferred
		// to through both branches, as tsc's inferToConditionalType does
		// (trpc's create(opts?: ValidateShape<TOptions, ...>)).
		for _, branch := range []types.Type{pType.TrueType, pType.FalseType} {
			found := c.collectConstraintsFromTypeSeen(branch, argType, seen)
			if _, naked := branch.(*types.TypeParameterType); naked {
				for i := range found {
					found[i].Confidence = min(found[i].Confidence, confidenceNakedBranch)
				}
			}
			constraints = append(constraints, found...)
		}

	case *types.IndexedAccessType:
		// R['_def']['ctx'] from S['_def']['ctx']: object from object and
		// index from index, as tsc infers between two indexed accesses.
		if a, ok := argType.(*types.IndexedAccessType); ok {
			constraints = append(constraints, c.collectConstraintsFromTypeSeen(pType.ObjectType, a.ObjectType, seen)...)
			constraints = append(constraints, c.collectConstraintsFromTypeSeen(pType.IndexType, a.IndexType, seen)...)
		} else if t := c.simplifiedIndexedAccess(pType, 0); t != nil && t != types.Type(pType) {
			// `{ [P in K]: { name: P } }[K]` is { name: K }.
			constraints = append(constraints, c.collectConstraintsFromTypeSeen(t, argType, seen)...)
		}

	case *types.UnionType:
		// An object argument infers only to the members its discriminant
		// matches (`{ kind: 'b', data: [1] }` against `{ kind: 'a', data: T }
		// | { kind: 'b', data: T[] }`), as tsc's inferToMultipleTypes
		// discriminates the target first.
		if narrowed := discriminatedInferenceTarget(pType, argType); narrowed != nil {
			constraints = append(constraints, c.collectConstraintsFromTypeSeen(narrowed, argType, seen)...)
			break
		}
		// T | undefined (one naked type parameter beside fixed members): the
		// argument's members matching a fixed member are left out, and the
		// rest infers T, as tsc's inferFromMatchingTypes does. So does an
		// indexed access beside fixed members (inferRouterContext<R> |
		// undefined).
		var target types.Type
		tp, fixed := c.nakedTypeParamUnion(pType)
		if tp != nil {
			target = tp
		} else if ia, iaFixed := c.indexedAccessUnion(pType); ia != nil {
			target, fixed = ia, iaFixed
		}
		if target != nil {
			var rest []types.Type
			argMembers := []types.Type{argType}
			if au, ok := argType.(*types.UnionType); ok {
				argMembers = au.Types
			}
			for _, m := range argMembers {
				matched := false
				for _, f := range fixed {
					if c.typesEqual(m, f) {
						matched = true
						break
					}
				}
				if !matched {
					rest = append(rest, m)
				}
			}
			if len(rest) > 0 {
				var src types.Type = rest[0]
				if len(rest) > 1 {
					src = types.NewUnionType(rest...)
				}
				constraints = append(constraints, c.collectConstraintsFromTypeSeen(target, src, seen)...)
			}
			break
		}
		// A union argument against a union parameter: members identical on
		// both sides (null, undefined) match each other, and the rest infer
		// to the rest (tsc's inferFromMatchingTypes): `null | (() => void)`
		// against `((v: T) => R) | undefined | null`.
		if au, ok := argType.(*types.UnionType); ok {
			var restArgs, restParams []types.Type
			matchedParam := make([]bool, len(pType.Types))
			for _, a := range au.Types {
				matched := false
				for j, p := range pType.Types {
					if c.typesEqual(a, p) && sameTypeParameter(a, p) {
						matched, matchedParam[j] = true, true
						break
					}
				}
				if !matched {
					restArgs = append(restArgs, a)
				}
			}
			for j, p := range pType.Types {
				if !matchedParam[j] {
					restParams = append(restParams, p)
				}
			}
			if len(restArgs) > 0 && len(restArgs) < len(au.Types) && len(restParams) > 0 {
				var src, dst types.Type = restArgs[0], restParams[0]
				if len(restArgs) > 1 {
					src = types.NewUnionType(restArgs...)
				}
				if len(restParams) > 1 {
					dst = types.NewUnionType(restParams...)
				}
				constraints = append(constraints, c.collectConstraintsFromTypeSeen(dst, src, seen)...)
				break
			}
		}
		if paired, restParam, restArg := pairReferences(pType, argType); len(paired) > 0 {
			for _, pair := range paired {
				constraints = append(constraints, c.collectConstraintsFromTypeSeen(pair[0], pair[1], seen)...)
			}
			if restParam != nil && restArg != nil {
				constraints = append(constraints, c.collectConstraintsFromTypeSeen(restParam, restArg, seen)...)
			}
			break
		}
		// References to one alias on both sides pair up (an import cycle's
		// TRPCResponse<T, E> | TRPCResponseMessage<T, E> against the same).
		if au, ok := argType.(*types.UnionType); ok {
			paired := false
			for _, a := range au.Types {
				ar, ok := a.(*types.GenericTypeAliasForwardReference)
				if !ok {
					continue
				}
				for _, p := range pType.Types {
					if pr, ok := p.(*types.GenericTypeAliasForwardReference); ok && pr.AliasName == ar.AliasName {
						constraints = append(constraints, c.collectConstraintsFromTypeSeen(p, a, seen)...)
						paired = true
						break
					}
				}
			}
			if paired {
				break
			}
		}
		// One naked type parameter beside generic members (T | Promise<T>):
		// each argument member is inferred to the generic members first, and
		// the members none of them infers from go to the naked one (tsc's
		// inferToMultipleTypes): Promise<number> infers T = number.
		var naked *types.TypeParameterType
		nakedCount := 0
		for _, m := range pType.Types {
			if t, ok := m.(*types.TypeParameterType); ok {
				naked = t
				nakedCount++
			}
		}
		if nakedCount == 1 && len(pType.Types) > 1 {
			argMembers := []types.Type{argType}
			if au, ok := argType.(*types.UnionType); ok {
				argMembers = au.Types
			}
			var rest []types.Type
			for _, a := range argMembers {
				matched := false
				for _, m := range pType.Types {
					if m == naked {
						continue
					}
					if cs := c.collectConstraintsFromTypeSeen(m, a, seen); len(cs) > 0 {
						constraints = append(constraints, cs...)
						matched = true
					}
				}
				if !matched {
					rest = append(rest, a)
				}
			}
			if len(rest) > 0 {
				var src types.Type = rest[0]
				if len(rest) > 1 {
					src = types.NewUnionType(rest...)
				}
				constraints = append(constraints, c.collectConstraintsFromTypeSeen(naked, src, seen)...)
			}
			break
		}
		if nakedCount > 1 && c.inferringReturn {
			// Each of `TResult1 | TResult2` is inferred the whole of it.
			// FIXME: arguments infer to the first of them only.
			for _, m := range pType.Types {
				constraints = append(constraints, c.collectConstraintsFromTypeSeen(m, argType, seen)...)
			}
			break
		}
		// A union argument infers member by member (tsc's
		// inferToMultipleTypes): TRPCErrorResponse<E> | TRPCSuccessResponse<D>
		// against TRPCErrorResponse<any> | TRPCSuccessResponse<TOutput> | ...
		// Intersections of unions count as the unions they normalize to.
		argMembers := []types.Type{argType}
		if au, ok := argType.(*types.UnionType); ok {
			argMembers = au.Types
		}
		if spread := distributeIntersectionMembers(&types.UnionType{Types: argMembers}); len(spread.Types) > 1 {
			distributed := distributeIntersectionMembers(pType)
			for _, a := range spread.Types {
				constraints = append(constraints, c.collectConstraintsFromTypeSeen(distributed, a, seen)...)
			}
			break
		}
		// For union parameter types like T | Getter<T> | Node<T>,
		// try matching argType against each union member and collect constraints from the best match.
		// The member that produces the most constraints (deepest structural match) wins.
		var bestMemberConstraints []TypeParameterConstraint
		for _, memberType := range pType.Types {
			memberConstraints := c.collectConstraintsFromTypeSeen(memberType, argType, seen)
			if len(memberConstraints) > len(bestMemberConstraints) {
				bestMemberConstraints = memberConstraints
			}
		}
		if len(bestMemberConstraints) > 0 {
			constraints = append(constraints, bestMemberConstraints...)
			if checkerDebug {
				debugPrintf("// [Checker Constraints] Union type: collected %d constraints from best-matching member\n", len(bestMemberConstraints))
			}
		}

		// Add more cases for other generic type constructs as needed
	}

	return constraints
}

// solveTypeParameterConstraints attempts to solve the collected constraints
func (c *Checker) solveTypeParameterConstraints(constraints []TypeParameterConstraint) map[*types.TypeParameter]types.Type {
	solution := make(map[*types.TypeParameter]types.Type)

	bestConfidence := make(map[*types.TypeParameter]int)
	bestTypes := make(map[*types.TypeParameter][]types.Type)
	bestCombine := make(map[*types.TypeParameter]bool)
	contra := make(map[*types.TypeParameter]bool) // only callbacks' parameters gave the best types
	// nullables holds the null and undefined candidates at the best
	// confidence, which getCommonSupertype sets aside and adds back.
	nullables := make(map[*types.TypeParameter][]types.Type)
	isNullish := func(t types.Type) bool { return t == types.Null || t == types.Undefined }
	isNullable := func(t types.Type) bool { return c.strictNullChecks && isNullish(t) }

	for _, constraint := range constraints {
		tp := constraint.TypeParameter
		existing, exists := bestConfidence[tp]
		if exists && constraint.Confidence < existing {
			continue
		}
		if !exists || constraint.Confidence > existing {
			bestConfidence[tp] = constraint.Confidence
			delete(bestTypes, tp)
			delete(nullables, tp)
		}
		if isNullable(constraint.InferredType) {
			nullables[tp] = appendUniqueType(nullables[tp], constraint.InferredType)
			continue
		}
		if u, ok := constraint.InferredType.(*types.UnionType); ok && slices.ContainsFunc(u.Types, isNullable) {
			var rest []types.Type
			for _, m := range u.Types {
				if isNullable(m) {
					nullables[tp] = appendUniqueType(nullables[tp], m)
				} else {
					rest = append(rest, m)
				}
			}
			if len(rest) == 0 {
				continue
			}
			constraint.InferredType = types.NewUnionType(rest...)
		}
		cur, has := bestTypes[tp]
		allContra := has && contra[tp] && constraint.Contra
		if !has || cur[0] == types.Never || !constraint.Contra {
			contra[tp] = constraint.Contra
		}
		switch {
		case !has:
			bestTypes[tp] = []types.Type{constraint.InferredType}
			bestCombine[tp] = constraint.Combine
		case allContra && len(cur) == 1 && !constraint.Combine:
			// What every callback takes is their common subtype.
			if c.rel.IsAssignable(constraint.InferredType, cur[0]) && !c.rel.IsAssignable(cur[0], constraint.InferredType) {
				bestTypes[tp] = []types.Type{constraint.InferredType}
			}
		case constraint.InferredType == types.Never:
			// never is a subtype of any other candidate.
		case len(cur) == 1 && (cur[0] == types.Never || !c.strictNullChecks && !constraint.Contra && isNullish(cur[0])):
			// So are null and undefined without strictNullChecks.
			bestTypes[tp], bestCombine[tp] = []types.Type{constraint.InferredType}, constraint.Combine
		case isPrimitiveSupertype(constraint.InferredType) && c.allLiteralsOf(cur, constraint.InferredType):
			// The supertype of the candidates: `clamp(0, n)` is a number.
			bestTypes[tp] = []types.Type{constraint.InferredType}
			bestCombine[tp] = constraint.Combine
		case bestCombine[tp] && constraint.Combine:
			// Literal candidates unite only when they share a base type
			// (literalTypesWithSameBaseType); otherwise the first stays.
			if c.sameLiteralBase(cur[0], constraint.InferredType) {
				bestTypes[tp] = appendUniqueType(cur, constraint.InferredType)
			}
		case isObjectLiteralType(constraint.InferredType) && !slices.ContainsFunc(cur, func(t types.Type) bool { return !isObjectLiteralType(t) }):
			// Object literals unite (unionObjectAndArrayLiteralCandidates).
			bestTypes[tp] = appendUniqueType(cur, constraint.InferredType)
		case len(cur) == 1 && isObjectTypeCandidate(cur[0]) && isObjectTypeCandidate(constraint.InferredType) &&
			// Among equally good object candidates keep the first unless a
			// later one is a strict supertype of it (getCommonSupertype).
			c.rel.IsAssignable(cur[0], constraint.InferredType) && !c.rel.IsAssignable(constraint.InferredType, cur[0]):
			bestTypes[tp] = []types.Type{constraint.InferredType}
		case len(cur) == 1 && c.isCarried(cur[0]) && c.isCarried(constraint.InferredType) && c.rel.IsAssignable(constraint.InferredType, cur[0]):
			// `<T, U extends T>(a: T, b: U)` as a `(a: B, b: B) => C`: what
			// both parameters take is U.
			bestTypes[tp] = []types.Type{constraint.InferredType}
		case len(cur) == 1 && isNeverArray(cur[0]) && isArrayCandidate(constraint.InferredType):
			bestTypes[tp] = []types.Type{constraint.InferredType} // `two([], ["a"])`
		}
	}
	for tp, ns := range nullables {
		bestTypes[tp] = append(bestTypes[tp], ns...)
	}
	c.preferRestCandidates(constraints, bestTypes)

	// Convert best constraints to solution
	for typeParam, inferredTypes := range bestTypes {
		var inferredType types.Type
		if len(inferredTypes) == 1 {
			inferredType = inferredTypes[0]
		} else {
			inferredType = types.NewUnionType(inferredTypes...)
		}
		solution[typeParam] = inferredType
		if checkerDebug {
			debugPrintf("// [Checker Solve] %s = %s (confidence: %d)\n",
				typeParam.Name, inferredType.String(), bestConfidence[typeParam])
		}
	}

	return solution
}

// isPrimitiveSupertype reports whether t is made of primitive types, at least
// one of them more than a literal: number, string | 1, an enum.
func isPrimitiveSupertype(t types.Type) bool {
	return !isLiteralLike(t) && !slices.ContainsFunc(unionMembers(t), func(m types.Type) bool {
		_, isEnum := m.(*types.EnumType)
		return !isEnum && !isTypeofPrimitive(m) && !isUnitType(m)
	})
}

// allLiteralsOf reports whether all candidates are literals of the primitive
// type t.
func (c *Checker) allLiteralsOf(candidates []types.Type, t types.Type) bool {
	return !slices.ContainsFunc(candidates, func(m types.Type) bool {
		return !isLiteralLike(m) || !c.rel.IsAssignable(m, t)
	})
}

// sameLiteralBase reports whether two candidates made of literals widen to the
// same primitive; other candidates (index signature values) always unite.
func (c *Checker) sameLiteralBase(a, b types.Type) bool {
	if !isLiteralLike(a) || !isLiteralLike(b) {
		return true
	}
	return c.baseTypeOfLiteralForReport(a).Equals(c.baseTypeOfLiteralForReport(b))
}

func markConstraintsCombine(constraints []TypeParameterConstraint) {
	for i := range constraints {
		constraints[i].Combine = true
	}
}

func appendUniqueType(typeList []types.Type, typ types.Type) []types.Type {
	if typ == nil {
		return typeList
	}
	for _, existing := range typeList {
		if existing != nil && existing.Equals(typ) {
			return typeList
		}
	}
	return append(typeList, typ)
}

func propertyMatchesIndexSignatureKey(propName string, keyType types.Type) bool {
	switch keyType {
	case types.Any, types.String:
		return true
	case types.Number:
		return isNumericPropertyName(propName)
	default:
		return false
	}
}

func indexSignatureKeysOverlap(targetKeyType, sourceKeyType types.Type) bool {
	if targetKeyType == types.Any || sourceKeyType == types.Any {
		return true
	}
	if targetKeyType == types.String {
		return sourceKeyType == types.String || sourceKeyType == types.Number
	}
	return targetKeyType == sourceKeyType
}

func isNumericPropertyName(propName string) bool {
	if propName == "" {
		return false
	}
	for _, char := range propName {
		if char < '0' || char > '9' {
			return false
		}
	}
	return true
}

// substituteTypeParameters creates a new signature with type parameters replaced by inferred types
func (c *Checker) substituteTypeParameters(sig *types.Signature, solution map[*types.TypeParameter]types.Type) *types.Signature {
	memo := make(map[types.Type]types.Type)

	// Helper function to substitute type parameters in a type. Every result
	// is memoized: router types share subterms, and substituting a shared
	// union or mapped type once per path was exponential.
	var substitute, substituteUncached func(t types.Type) types.Type
	substitute = func(t types.Type) types.Type {
		if t == nil {
			return nil
		}
		if substituted, ok := memo[t]; ok {
			return substituted
		}
		r := substituteUncached(t)
		memo[t] = r
		return r
	}
	substituteUncached = func(t types.Type) types.Type {
		switch typ := t.(type) {
		case *types.TypePredicateType:
			if inner := substitute(typ.Type); inner != typ.Type {
				return &types.TypePredicateType{ParameterName: typ.ParameterName, Type: inner, Asserts: typ.Asserts}
			}
			return typ
		case *types.TypeParameterType:
			if inferredType, found := solution[typ.Parameter]; found {
				return inferredType
			}
			return typ // Keep unresolved type parameters
		case *types.ArrayType:
			return &types.ArrayType{ElementType: substitute(typ.ElementType)}
		case *types.ReadonlyType:
			return types.NewReadonlyType(substitute(typ.InnerType))
		case *types.UnionType:
			var newTypes []types.Type
			for _, memberType := range typ.Types {
				newTypes = append(newTypes, substitute(memberType))
			}
			return types.NewUnionType(newTypes...)
		case *types.IntersectionType:
			newTypes := make([]types.Type, len(typ.Types))
			for i, memberType := range typ.Types {
				newTypes[i] = substitute(memberType)
			}
			return types.NewIntersectionType(newTypes...)
		case *types.StringMappingType:
			return types.NewStringMappingType(typ.Kind, substitute(typ.Type))
		case *types.TemplateLiteralType:
			return c.mapTemplateHoles(typ, substitute)
		case *types.InstantiatedType:
			newArgs := make([]types.Type, len(typ.TypeArguments))
			for i, a := range typ.TypeArguments {
				newArgs[i] = substitute(a)
			}
			return types.NewInstantiatedType(typ.Generic, newArgs)
		case *types.ParameterizedForwardReferenceType:
			// Substitute type parameters in the type arguments
			var newTypeArgs []types.Type
			for _, typeArg := range typ.TypeArguments {
				newTypeArgs = append(newTypeArgs, substitute(typeArg))
			}
			// Create a new parameterized forward reference with substituted type arguments
			return &types.ParameterizedForwardReferenceType{
				ClassName:     typ.ClassName,
				TypeArguments: newTypeArgs,
				Scope:         typ.Scope,
			}
		case *types.ObjectType:
			// An object that mentions none of the inferred parameters is kept:
			// copying zod's class types (and expanding every mapped type in
			// their methods) per call was exponential.
			if !typ.Pending && !types.MentionsAnyTypeParameter(typ, solution) {
				memo[t] = typ
				return typ
			}
			// An instantiation of a generic (ZodObject<Shape, ...>) is
			// re-instantiated with substituted arguments: the cached
			// instantiation, without copying and expanding every member.
			if g := typ.Instantiates; g != nil && len(typ.GenericArgs) == len(g.TypeParameters) {
				args := make([]types.Type, len(typ.GenericArgs))
				for i, a := range typ.GenericArgs {
					args[i] = substitute(a)
				}
				inst := c.instantiateGenericType(g, args, nil)
				memo[t] = inst
				return inst
			}

			// For ObjectType, we need to substitute in properties and
			// signatures. They are filled in when first read: a call's result
			// reaches whole library graphs (vitest's TestAPI, whose fixture
			// members each map over the test context) that copied and
			// expanded eagerly did not finish.
			newObj := &types.ObjectType{
				PropertyDocs:       typ.PropertyDocs,
				Doc:                typ.Doc,
				ClassMeta:          typ.ClassMeta,
				IsReflectIntrinsic: typ.IsReflectIntrinsic,
				IsInterface:        typ.IsInterface,
			}
			memo[t] = newObj
			typ.CopyDisplay(newObj, substitute)
			env := c.env
			newObj.SetLazyMembers(typ, solutionByName(solution), func(newObj *types.ObjectType) {
				saved := c.env
				c.env = env
				defer func() { c.env = saved }()
				c.noteFilled(typ, newObj, solutionByName(solution), env)
				c.speculate(func() { c.fillSubstitutedMembers(typ, newObj, solution, substitute) })
			})
			return newObj
		case *types.TupleType:
			if typ.Variadic != nil {
				return typ.MapVariadic(substitute, c.resolveSpread)
			}
			// Substitute type parameters in tuple element types
			var newElementTypes []types.Type
			for _, elemType := range typ.ElementTypes {
				newElementTypes = append(newElementTypes, substitute(elemType))
			}
			var newRestType types.Type
			if typ.RestElementType != nil {
				newRestType = substitute(typ.RestElementType)
			}
			return &types.TupleType{
				ElementTypes:     newElementTypes,
				OptionalElements: typ.OptionalElements,
				RestElementType:  newRestType,
			}
		case *types.MappedType:
			// A homomorphic mapped type over an array or tuple maps its
			// elements, and over a union each member.
			byName := make(map[string]types.Type, len(solution))
			for p, arg := range solution {
				byName[p.Name] = arg
			}
			if mapped := c.mapHomomorphicOverArray(typ, byName, map[types.Type]types.Type{}); mapped != nil {
				return mapped
			}
			if mapped := c.distributeHomomorphicMapped(typ, byName); mapped != nil {
				return mapped
			}
			// Substitute type parameters in the constraint and value types
			constraint := typ.ConstraintType
			if keyof, ok := constraint.(*types.KeyofType); ok {
				// Homomorphic: `[k in keyof T]` keeps T's `?` and `readonly`
				// once T is a concrete object (zod's flatten).
				operand := substitute(keyof.OperandType)
				if _, ok := c.structuralObject(operand); ok {
					constraint = &types.KeyofType{OperandType: operand}
				} else {
					constraint = c.computeKeyofType(operand)
				}
			} else {
				constraint = substitute(constraint)
			}
			substitutedMapped := &types.MappedType{
				TypeParameter:    typ.TypeParameter,
				ConstraintType:   constraint,
				ValueType:        substitute(typ.ValueType),
				ReadonlyModifier: typ.ReadonlyModifier,
				OptionalModifier: typ.OptionalModifier,
			}
			if typ.NameType != nil {
				substitutedMapped.NameType = substitute(typ.NameType)
			}

			if typ.ModifiersType != nil {
				substitutedMapped.ModifiersType = substitute(typ.ModifiersType)
			}
			// After substitution, expand the mapped type to a concrete ObjectType
			expanded := c.expandMappedType(substitutedMapped)
			if expanded == nil {
				return substitutedMapped
			}
			if checkerDebug {
				debugPrintf("// [Checker Substitute] Expanded mapped type: %s -> %s\n",
					substitutedMapped.String(), expanded.String())
			}
			return expanded
		case *types.KeyofType:
			return c.computeKeyofType(substitute(typ.OperandType))
		case *types.IndexedAccessType:
			objectType, indexType := substitute(typ.ObjectType), substitute(typ.IndexType)
			if resolved := c.instantiatedIndexedAccess(objectType, indexType); resolved != nil {
				return resolved
			}
			return &types.IndexedAccessType{ObjectType: objectType, IndexType: indexType}
		case *types.ConditionalType:
			// `undefined extends T[k] ? never : k` in a return type: decided
			// once T is inferred (zod's optionalKeys).
			// Distributive over a naked type parameter solved to a union.
			if tp, ok := typ.CheckType.(*types.TypeParameterType); ok {
				if arg, found := solution[tp.Parameter]; found {
					if arg == types.Never {
						return types.Never
					}
					if union, ok := arg.(*types.UnionType); ok {
						memberSolution := maps.Clone(solution)
						results := make([]types.Type, 0, len(union.Types))
						for _, member := range union.Types {
							memberSolution[tp.Parameter] = member
							r := c.substituteTypeParameters(&types.Signature{ReturnType: typ}, memberSolution).ReturnType
							if r != types.Never {
								results = append(results, c.expandConcreteMapped(r))
							}
						}
						if len(results) == 0 {
							return types.Never
						}
						return types.NewUnionType(results...)
					}
				}
			}
			root, args := typ, map[string]types.Type{}
			if d := typ.Distributed; d != nil {
				root = d.Root
				for name, a := range d.Args {
					args[name] = substitute(a)
				}
			}
			for p, t := range solution {
				if _, has := args[p.Name]; !has && types.MentionsTypeParameter(root, p) {
					args[p.Name] = t
				}
			}
			if typ.Distributed != nil {
				return c.substituteTypes(root, args)
			}
			check, ext := substitute(typ.CheckType), substitute(typ.ExtendsType)
			trueT, falseT := substitute(typ.TrueType), substitute(typ.FalseType)
			if resolved := c.computeInstantiated(typ, check, ext, trueT, falseT); resolved != nil {
				return resolved
			}
			return &types.ConditionalType{CheckType: check, ExtendsType: ext, TrueType: trueT, FalseType: falseT, Distributed: c.distribute(root, args)}
		case *types.GenericTypeAliasForwardReference:
			args := make([]types.Type, len(typ.TypeArguments))
			for i, a := range typ.TypeArguments {
				args[i] = substitute(a)
			}
			ref := &types.GenericTypeAliasForwardReference{AliasName: typ.AliasName, TypeArguments: args, Scope: typ.Scope}
			if settled := c.settleNoInfer(ref); settled != types.Type(ref) {
				return settled
			}
			if awaitsInference(ref) {
				return ref
			}
			if inst := c.instantiateAliasReference(ref); inst != nil {
				return inst
			}
			return ref
		case *types.GenericType:
			// A generic method of an instantiated type (tRPC's
			// procedure.query<$Output>, whose result names the root's
			// TOptions) takes the solution in its body, as substituteTypes
			// does it.
			if !types.MentionsAnyTypeParameter(typ, solution) {
				return typ
			}
			return c.substituteTypes(typ, solutionByName(solution))
		// Add more cases as needed
		default:
			return typ
		}
	}

	// Substitute in parameter types
	var newParamTypes []types.Type
	for _, paramType := range sig.ParameterTypes {
		newParamTypes = append(newParamTypes, substitute(paramType))
	}

	// Substitute in return type
	var newReturnType types.Type
	if sig.ReturnType != nil {
		newReturnType = substitute(sig.ReturnType)
	}

	// Substitute in rest parameter type
	var newRestParamType types.Type
	if sig.RestParameterType != nil {
		newRestParamType = substitute(sig.RestParameterType)
	}

	return &types.Signature{
		TypeParameters:    sig.TypeParameters,
		OuterSubstitution: c.outerSubstitutionOf(sig, solution),
		ParameterNames:    sig.ParameterNames,
		ParameterTypes:    newParamTypes,
		ReturnType:        newReturnType,
		OptionalParams:    sig.OptionalParams, // Copy as-is
		IsVariadic:        sig.IsVariadic,
		StrictVariance:    sig.StrictVariance,
		ParamOfTypeParam:  sig.NoteReplacedParams(newParamTypes),
		IsMethodDecl:      sig.IsMethodDecl,
		RestParameterType: newRestParamType,
		ThisType:          substituteThis(sig.ThisType, substitute),
	}
}

// readsOuterParameters reports whether a type parameter of sig has a
// constraint or default, which may name those of the type sig belongs to.
func readsOuterParameters(sig *types.Signature) bool {
	return slices.ContainsFunc(sig.TypeParameters, func(tp *types.TypeParameter) bool {
		return tp != nil && (tp.Constraint != nil || tp.Default != nil)
	})
}

// outerSubstitutionOf is the substitution a generic member signature's own
// type parameters' constraints and defaults are to be read through once solution
// instantiates the type it belongs to (Signature.OuterSubstitution).
func (c *Checker) outerSubstitutionOf(sig *types.Signature, solution map[*types.TypeParameter]types.Type) map[string]types.Type {
	if !readsOuterParameters(sig) || len(solution) == 0 {
		return sig.OuterSubstitution
	}
	later := make(map[string]types.Type, len(solution))
	for tp, t := range solution {
		later[tp.Name] = t
	}
	return c.mergeOuterSubstitution(sig.OuterSubstitution, later)
}

// solutionByName is solution keyed by parameter name, as a lazily filled
// object reports what it will be substituted with (ObjectType.LazySource).
func solutionByName(solution map[*types.TypeParameter]types.Type) map[string]types.Type {
	names := make(map[string]types.Type, len(solution))
	for tp, v := range solution {
		names[tp.Name] = v
	}
	return names
}

// fillSubstitutedMembers fills in newObj's members: typ's, substituted.
func (c *Checker) fillSubstitutedMembers(typ, newObj *types.ObjectType, solution map[*types.TypeParameter]types.Type, substitute func(types.Type) types.Type) {
	newObj.Properties = make(map[string]types.Type)
	newObj.OptionalProperties = typ.OptionalProps()
	newObj.ReadOnlyProperties = typ.ReadOnlyProps()
	newObj.StringKeys = typ.StringKeyNames()
	newObj.BaseTypes = typ.Bases()
	defer c.lateMembers(typ, newObj, substitute)()
	if len(typ.Bases()) > 0 {
		// Inherited members are read through the bases.
		newObj.BaseTypes = make([]types.Type, len(typ.Bases()))
		for i, base := range typ.Bases() {
			newObj.BaseTypes[i] = substitute(base)
		}
	}
	for _, name := range typ.PropertyNames() {
		if late, ok := newObj.Properties[name].(*types.LateType); ok {
			newObj.SetProperty(name, types.Unwrap(late))
			continue
		}
		newObj.SetProperty(name, substitute(typ.Props()[name]))
	}
	typ.CopyWriteTypes(newObj, substitute)
	for _, indexSig := range typ.IndexSigs() {
		if indexSig == nil {
			continue
		}
		newObj.IndexSignatures = append(newObj.IndexSignatures, &types.IndexSignature{
			ParamName:      indexSig.ParamName,
			KeyType:        substitute(indexSig.KeyType),
			ValueType:      substitute(indexSig.ValueType),
			IsMapped:       indexSig.IsMapped,
			TypeParameter:  indexSig.TypeParameter,
			ConstraintType: substitute(indexSig.ConstraintType),
			Synthetic:      indexSig.Synthetic,
			SymbolName:     indexSig.SymbolName,
		})
	}
	for _, sig := range typ.CallSigs() {
		newObj.CallSignatures = append(newObj.CallSignatures, c.substituteMemberSignature(sig, solution, substitute))
	}
	for _, sig := range typ.ConstructSigs() {
		newObj.ConstructSignatures = append(newObj.ConstructSignatures, c.substituteMemberSignature(sig, solution, substitute))
	}
}

// substituteMemberSignature substitutes in a signature that is a member of an
// object type. The signature's own type parameters shadow solution entries for
// the same parameters, so those are left alone.
func (c *Checker) substituteMemberSignature(sig *types.Signature, solution map[*types.TypeParameter]types.Type, substitute func(types.Type) types.Type) *types.Signature {
	var inner map[*types.TypeParameter]types.Type
	for _, tp := range sig.TypeParameters {
		if _, ok := solution[tp]; ok {
			if inner == nil {
				inner = make(map[*types.TypeParameter]types.Type, len(solution))
				for k, v := range solution {
					inner[k] = v
				}
			}
			delete(inner, tp)
		}
	}
	if inner == nil {
		return c.substituteInSignature(sig, solution, substitute)
	}
	return c.substituteTypeParameters(sig, inner)
}

// substituteInSignature is a helper to substitute type parameters in a signature
func (c *Checker) substituteInSignature(sig *types.Signature, solution map[*types.TypeParameter]types.Type, substitute func(types.Type) types.Type) *types.Signature {
	// Substitute in parameter types
	var newParamTypes []types.Type
	for _, paramType := range sig.ParameterTypes {
		newParamTypes = append(newParamTypes, substitute(paramType))
	}

	// Substitute in return type
	var newReturnType types.Type
	if sig.ReturnType != nil {
		newReturnType = substitute(sig.ReturnType)
	}

	// Substitute in rest parameter type
	var newRestParamType types.Type
	if sig.RestParameterType != nil {
		newRestParamType = substitute(sig.RestParameterType)
	}

	return &types.Signature{
		TypeParameters:    sig.TypeParameters,
		OuterSubstitution: c.outerSubstitutionOf(sig, solution),
		ParameterNames:    sig.ParameterNames,
		ParameterTypes:    newParamTypes,
		ReturnType:        newReturnType,
		OptionalParams:    sig.OptionalParams, // Copy as-is
		IsVariadic:        sig.IsVariadic,
		StrictVariance:    sig.StrictVariance,
		ParamOfTypeParam:  sig.NoteReplacedParams(newParamTypes),
		IsMethodDecl:      sig.IsMethodDecl,
		RestParameterType: newRestParamType,
		ThisType:          substituteThis(sig.ThisType, substitute),
	}
}

// isPaseratiReflectCall checks if this is a Paserati.reflect<T>() call
func (c *Checker) isPaseratiReflectCall(node *parser.CallExpression) bool {
	// Check if the callee is Paserati.reflect
	memberExpr, ok := node.Function.(*parser.MemberExpression)
	if !ok {
		return false
	}

	// Check if the object is the Paserati identifier
	objIdent, ok := memberExpr.Object.(*parser.Identifier)
	if !ok || objIdent.Value != "Paserati" {
		return false
	}

	// Check if the property is "reflect"
	propIdent, ok := memberExpr.Property.(*parser.Identifier)
	if !ok || propIdent.Value != "reflect" {
		return false
	}

	// Must have exactly one type argument
	if len(node.TypeArguments) != 1 {
		return false
	}

	return true
}

// handlePaseratiReflect processes Paserati.reflect<T>() intrinsic calls
// It resolves the type argument T and stores it on the AST node for the compiler
func (c *Checker) handlePaseratiReflect(node *parser.CallExpression) {
	debugPrintf("// [Checker] Handling Paserati.reflect<T>() intrinsic\n")

	// Resolve the type argument
	if len(node.TypeArguments) != 1 {
		c.addError(node, "Paserati.reflect requires exactly one type argument")
		node.SetComputedType(types.Any)
		return
	}

	typeArg := c.resolveTypeAnnotation(node.TypeArguments[0])
	if typeArg == nil {
		c.addError(node, "could not resolve type argument for Paserati.reflect")
		node.SetComputedType(types.Any)
		return
	}

	if checkerDebug {
		debugPrintf("// [Checker] Paserati.reflect<T>() resolved T to: %s\n", typeArg.String())
	}

	// Store the resolved type on the AST node for the compiler
	node.ResolvedReflectType = typeArg

	// The return type is the Type interface (an object describing the type)
	// Create toJSONSchema method type: () => any
	toJSONSchemaType := types.NewFunctionType(&types.Signature{
		ParameterTypes: []types.Type{},
		ReturnType:     types.Any,
	})

	typeDescriptorType := types.NewObjectType().
		WithProperty("kind", types.String).
		WithOptionalProperty("name", types.String).
		WithOptionalProperty("properties", types.Any).
		WithOptionalProperty("elementType", types.Any).
		WithOptionalProperty("types", types.Any).
		WithOptionalProperty("parameters", types.Any).
		WithOptionalProperty("returnType", types.Any).
		WithProperty("toJSONSchema", toJSONSchemaType)

	node.SetComputedType(typeDescriptorType)
}

// checkTupleUnionRest checks the arguments from position first on against a
// rest parameter of a union of tuple types, together as one tuple.
func (c *Checker) checkTupleUnionRest(args []parser.Expression, first int, rest types.Type) {
	union, ok := rest.(*types.UnionType)
	if !ok || first >= len(args) {
		return
	}
	for _, m := range union.Types {
		if _, ok := m.(*types.TupleType); !ok {
			return
		}
	}
	given := &types.TupleType{}
	for _, arg := range args[first:] {
		if _, spread := arg.(*parser.SpreadElement); spread || arg.GetComputedType() == nil {
			return
		}
		given.ElementTypes = append(given.ElementTypes, arg.GetComputedType())
	}
	given.OptionalElements = make([]bool, len(given.ElementTypes))
	if !c.rel.IsAssignable(given, rest) {
		c.addErrorWithCode(args[first], errors.TS2345, c.argumentNotAssignableMessage(given, rest))
	}
}

// baseSignature is sig with its own type parameters replaced by their
// constraints, or unknown: what tsc infers from a generic function
// (getBaseSignature), whose type parameters mean nothing outside it.
func (c *Checker) baseSignature(sig *types.Signature) *types.Signature {
	if len(sig.TypeParameters) == 0 {
		return sig
	}
	solution := make(map[*types.TypeParameter]types.Type, len(sig.TypeParameters))
	for _, tp := range sig.TypeParameters {
		solution[tp] = types.Unknown
	}
	for _, tp := range sig.TypeParameters {
		if base := c.instantiatedConstraint(tp, solution); base != nil && !c.typeContainsTypeParameter(base) {
			solution[tp] = base
		}
	}
	base := c.substituteTypeParameters(sig, solution)
	base.TypeParameters = nil
	return base
}

func isBareTypeParameter(t types.Type) bool {
	_, ok := t.(*types.TypeParameterType)
	return ok
}

// isNeverArray reports whether t is the type of an empty array literal.
func isNeverArray(t types.Type) bool {
	arr, ok := t.(*types.ArrayType)
	return ok && arr.ElementType == types.Never
}

func isArrayCandidate(t types.Type) bool {
	switch t.(type) {
	case *types.ArrayType, *types.TupleType:
		return true
	}
	return false
}

// lacksElements reports whether t is the type of an object literal that has no
// elements to read.
func lacksElements(t types.Type) bool {
	if !isObjectLiteralType(t) {
		return false
	}
	obj := t.(*types.ObjectType)
	_, iterable := obj.Props()["__COMPUTED_PROPERTY__"]
	return !iterable && len(obj.IndexSigs()) == 0
}

func isObjectLiteralType(t types.Type) bool {
	obj, ok := t.(*types.ObjectType)
	return ok && obj.ObjectLiteral
}

func isObjectTypeCandidate(t types.Type) bool {
	_, ok := t.(*types.ObjectType)
	return ok
}

// overloadArgType is the argument arg, checked without context as t, as the
// parameter type param of a generic overload types it: a const context for a
// const type parameter, a tuple for one constrained to a tuple.
func (c *Checker) overloadArgType(arg parser.Expression, t, param types.Type) types.Type {
	if t2 := c.constContextType(arg, t, param, 0); t2 != t {
		return t2
	}
	lit, isArray := arg.(*parser.ArrayLiteral)
	if takesPairContext(arg, param) && c.contextRetries < maxContextRetries {
		c.contextRetries++
		defer func() { c.contextRetries-- }()
		c.speculate(func() {
			c.visitWithContext(arg, &ContextualType{ExpectedType: param, IsContextual: true, OfParameter: true})
		})
		inContext := arg.GetComputedType()
		arg.SetComputedType(t)
		if inContext != nil {
			return inContext
		}
		return t
	}
	if _, isParam := param.(*types.TypeParameterType); !isParam || !isArray {
		return t
	}
	apparent := c.apparentContextualType(param)
	if ro, ok := apparent.(*types.ReadonlyType); ok {
		apparent = ro.InnerType
	}
	if hintsTuple(apparent) {
		if tuple := c.elementTuple(lit); tuple != nil {
			return tuple
		}
		return t
	}
	if _, isTuple := apparent.(*types.TupleType); !isTuple {
		return t
	}
	elems := make([]types.Type, len(lit.Elements))
	for i, el := range lit.Elements {
		if _, isSpread := el.(*parser.SpreadElement); isSpread || el == nil || el.GetComputedType() == nil {
			return t
		}
		elems[i] = el.GetComputedType()
	}
	return &types.TupleType{ElementTypes: elems}
}

// overloadArgMatches reports whether argument j of the call is acceptable for
// a candidate parameter type: assignable, and (for an object literal written
// in place) free of excess properties.
// withOptionalParameters is sig with undefined in the type of each optional
// parameter, which it takes too under strictNullChecks.
func (c *Checker) withOptionalParameters(sig *types.Signature) *types.Signature {
	if !c.strictNullChecks || !slices.Contains(sig.OptionalParams, true) {
		return sig
	}
	out := *sig
	out.ParameterTypes = slices.Clone(sig.ParameterTypes)
	for i, optional := range sig.OptionalParams {
		if optional && i < len(out.ParameterTypes) && out.ParameterTypes[i] != nil {
			out.ParameterTypes[i] = types.OptionalDisplayType(out.ParameterTypes[i])
		}
	}
	return &out
}

func (c *Checker) overloadArgMatches(node *parser.CallExpression, j int, argType, paramType types.Type) bool {
	if !c.rel.IsAssignable(argType, paramType) && !c.fitsInContext(node, j, paramType) {
		return false
	}
	if c.overloadStrictAny && argType == types.Any && paramType != types.Any && paramType != types.Unknown {
		if _, isTypeParam := paramType.(*types.TypeParameterType); !isTypeParam {
			return false
		}
	}
	if j < len(node.Arguments) && node.Arguments[j] != nil {
		if _, spread := node.Arguments[j].(*parser.SpreadElement); !spread &&
			c.findExcessProperty(node.Arguments[j], paramType) != nil {
			return false
		}
	}
	return true
}

// maxContextRetries bounds the nesting of calls in arguments that are checked
// again for the context each overload gives them.
const maxContextRetries = 2

// fitsInContext reports whether argument j of the call, an expression or a
// function checked without context so far, fits paramType when that is its
// context: `{ open: [] }` for a Record<string, Order[]>, a tuple, a callback
// that returns one.
func (c *Checker) fitsInContext(node *parser.CallExpression, j int, paramType types.Type) bool {
	if j >= len(node.Arguments) || c.contextRetries >= maxContextRetries || paramType == nil || c.typeContainsTypeParameter(paramType) {
		return false
	}
	arg := node.Arguments[j]
	isFunction := c.isContextSensitiveFunction(arg)
	if fn, ok := types.RemoveNullishTypes(paramType).(*types.ObjectType); isFunction {
		if !ok || !fn.IsCallable() {
			return false
		}
		if typed, ok := c.typedCallbacks[arg]; ok {
			return c.rel.IsAssignable(typed, paramType)
		}
	} else if !takesReturnContext(arg) {
		return false
	}
	c.contextRetries++
	defer func() { c.contextRetries-- }()
	without := arg.GetComputedType()
	c.speculate(func() {
		c.visitWithContext(arg, &ContextualType{ExpectedType: paramType, IsContextual: true, OfParameter: true})
	})
	t := arg.GetComputedType()
	if isFunction && t != nil && c.typedCallbacks != nil {
		c.typedCallbacks[arg] = t
	}
	if t != nil && c.rel.IsAssignable(t, paramType) {
		return true
	}
	arg.SetComputedType(without)
	return false
}

// isLiteralLike reports whether t is a literal or enum member type, or a union
// of them.
func isLiteralLike(t types.Type) bool {
	switch tt := t.(type) {
	case *types.LiteralType, *types.EnumMemberType:
		return true
	case *types.UnionType:
		return !slices.ContainsFunc(tt.Types, func(m types.Type) bool { return !isLiteralLike(m) })
	}
	return false
}

// hasPrimitiveConstraint reports whether a type parameter's constraint admits
// primitive values (a primitive, literal, keyof or template literal type, or a
// union containing one), which stops inference widening its literal candidates.
func hasPrimitiveConstraint(constraint types.Type) bool {
	switch t := constraint.(type) {
	case nil:
		return false
	case *types.KeyofType, *types.LiteralType, *types.TemplateLiteralType, *types.StringMappingType, *types.EnumType, *types.EnumMemberType:
		return true
	case *types.ConditionalType:
		// Its default constraint: either branch. The checked type in the true
		// branch is what it extends too (`Extract<X, string>`).
		return hasPrimitiveConstraint(t.TrueType) || hasPrimitiveConstraint(t.FalseType) ||
			t.TrueType != nil && t.CheckType != nil && t.TrueType.Equals(t.CheckType) && hasPrimitiveConstraint(t.ExtendsType)
	case *types.IndexedAccessType:
		// `{ [K in keyof T]: K | `${K}.x` }[keyof T]` is what its template
		// makes of the keys: the paths of T, as they are usually written.
		mapped, ok := t.ObjectType.(*types.MappedType)
		if !ok || mapped.NameType != nil || mapped.ValueType == nil {
			return false
		}
		if hasPrimitiveConstraint(mapped.ValueType) {
			return true
		}
		members := []types.Type{mapped.ValueType}
		if u, ok := mapped.ValueType.(*types.UnionType); ok {
			members = u.Types
		}
		return slices.ContainsFunc(members, func(m types.Type) bool {
			tp, ok := m.(*types.TypeParameterType)
			return ok && tp.Parameter != nil && tp.Parameter.Name == mapped.TypeParameter && hasPrimitiveConstraint(mapped.ConstraintType)
		})
	case *types.UnionType:
		for _, m := range t.Types {
			if hasPrimitiveConstraint(m) {
				return true
			}
		}
		return false
	case *types.IntersectionType:
		// `keyof T & string`, as tsc's maybeTypeOfKind looks into either.
		for _, m := range t.Types {
			if hasPrimitiveConstraint(m) {
				return true
			}
		}
		return false
	}
	return constraint == types.String || constraint == types.Number || constraint == types.Boolean ||
		constraint == types.BigInt || constraint == types.Symbol
}

// markContextuallyTypedArguments records the unannotated parameters of function
// arguments that sit in a function-typed parameter position of the callee: they
// are contextually typed, so noImplicitAny does not apply to them even when the
// built-in's own typing leaves them as any.
func (c *Checker) markContextuallyTypedArguments(args []parser.Expression, callee types.Type) {
	if !c.noImplicitAny {
		return
	}
	var sigs []*types.Signature
	untyped := callee == types.Any
	switch t := callee.(type) {
	case *types.ObjectType:
		sigs = append(append(sigs, t.CallSigs()...), t.ConstructSigs()...)
	case *types.GenericType:
		if body, ok := t.Body.(*types.ObjectType); ok {
			sigs = append(append(sigs, body.CallSigs()...), body.ConstructSigs()...)
		}
	}
	for i, arg := range args {
		var params []*parser.Parameter
		var rest *parser.RestParameter
		switch fn := arg.(type) {
		case *parser.ArrowFunctionLiteral:
			params, rest = fn.Parameters, fn.RestParameter
		case *parser.FunctionLiteral:
			params, rest = fn.Parameters, fn.RestParameter
		default:
			continue
		}
		if untyped {
			// A callee we could not type (an import(), a loosely typed
			// built-in) may well give its callbacks a signature.
			c.markParametersContextual(params, rest)
			continue
		}
		for _, sig := range sigs {
			var pt types.Type
			switch {
			case i < len(sig.ParameterTypes):
				pt = sig.ParameterTypes[i]
			case sig.IsVariadic && sig.RestParameterType != nil:
				if arr, ok := sig.RestParameterType.(*types.ArrayType); ok {
					pt = arr.ElementType
				}
			}
			if pt == nil {
				continue
			}
			// An `any` parameter counts too: built-in callbacks are often
			// typed that loosely, and flagging their arguments would be noise.
			if pt == types.Any || c.parameterTypeIsFunctionLike(pt) {
				c.markParametersContextual(params, rest)
				break
			}
		}
	}
}

// parameterTypeIsFunctionLike reports whether a parameter type can supply a
// contextual signature: a callable type, a type parameter, or a union of such.
func (c *Checker) parameterTypeIsFunctionLike(t types.Type) bool {
	switch tt := t.(type) {
	case *types.ObjectType:
		return tt.IsCallable()
	case *types.GenericType:
		return c.parameterTypeIsFunctionLike(tt.Body)
	case *types.TypeParameterType:
		return true
	case *types.UnionType:
		for _, m := range tt.Types {
			if c.parameterTypeIsFunctionLike(m) {
				return true
			}
		}
	}
	return false
}

// markContextuallyTypedFunction marks the unannotated parameters of the function
// expressions an expression contains in the positions a contextual type reaches
// (the expression itself, object literal members, array elements, either side
// of `??`, `||`, `&&` and `?:`), for noImplicitAny.
func (c *Checker) markContextuallyTypedFunction(node parser.Node, expected types.Type) {
	if !c.noImplicitAny || expected == nil || expected == types.Any || expected == types.Unknown {
		return
	}
	c.markFunctionsAgainst(node, expected, 0)
}

// markFunctionsAgainst marks the functions under node that expected gives a
// contextual signature, following object literal members and array elements
// into the matching parts of expected. A function whose contextual type
// cannot be callable (unknown, a primitive, a non-callable object, a member
// expected does not have) keeps its implicit any, as in tsc. A nil expected
// means the type could not be taken apart here, and everything under node is
// marked.
func (c *Checker) markFunctionsAgainst(node parser.Node, expected types.Type, depth int) {
	if node == nil || depth > 6 {
		return
	}
	if expected == nil {
		c.markFunctionsUnder(node, depth)
		return
	}
	switch n := node.(type) {
	case *parser.ArrowFunctionLiteral, *parser.FunctionLiteral, *parser.ShorthandMethod, *parser.MethodDefinition:
		if mayGiveSignature(expected) && !c.markContextualPrefix(n, expected) {
			c.markFunctionsUnder(n, depth)
		}
	case *parser.ObjectLiteral:
		for _, prop := range n.Properties {
			if t, known := c.contextualMemberType(expected, prop.Key); !known {
				c.markFunctionsUnder(prop.Value, depth+1)
			} else if t != nil {
				c.markFunctionsAgainst(prop.Value, t, depth+1)
			}
		}
	case *parser.ArrayLiteral:
		var elem types.Type
		if arr, ok := expected.(*types.ArrayType); ok {
			elem = arr.ElementType
		}
		for _, e := range n.Elements {
			c.markFunctionsAgainst(e, elem, depth+1)
		}
	case *parser.TernaryExpression:
		c.markFunctionsAgainst(n.Consequence, expected, depth+1)
		c.markFunctionsAgainst(n.Alternative, expected, depth+1)
	case *parser.InfixExpression:
		switch n.Operator {
		case "??", "||":
			c.markFunctionsAgainst(n.Left, expected, depth+1)
			c.markFunctionsAgainst(n.Right, expected, depth+1)
		case "&&", ",":
			c.markFunctionsAgainst(n.Right, expected, depth+1)
		}
	default:
		c.markFunctionsUnder(node, depth)
	}
}

// mayGiveSignature reports whether a contextual type may supply a function
// with a signature; only types that plainly cannot are ruled out.
func mayGiveSignature(t types.Type) bool {
	switch tt := t.(type) {
	case *types.Primitive:
		return tt == types.Any
	case *types.LiteralType:
		return false
	case *types.ObjectType:
		return tt.IsCallable()
	case *types.UnionType:
		for _, m := range tt.Types {
			if mayGiveSignature(m) {
				return true
			}
		}
		return false
	case *types.IntersectionType:
		for _, m := range tt.Types {
			if mayGiveSignature(m) {
				return true
			}
		}
		return false
	}
	return true
}

// contextualMemberType is the contextual type expected gives the object
// literal member with the given key: a property, else an index signature's
// value. known is false when expected cannot be taken apart here; a nil type
// with known true means the member has no contextual type.
func (c *Checker) contextualMemberType(expected types.Type, key parser.Expression) (t types.Type, known bool) {
	name, numeric := "", false
	switch k := key.(type) {
	case *parser.Identifier:
		name = k.Value
	case *parser.StringLiteral:
		name = k.Value
	case *parser.NumberLiteral:
		name, numeric = jsNumberKey(k.Value), true
	default:
		return nil, false
	}
	if mt, ok := expected.(*types.MappedType); ok {
		expected = c.expandMappedType(mt)
	}
	switch e := expected.(type) {
	case *types.Primitive:
		if e == types.Any {
			return nil, false
		}
		return nil, true
	case *types.ObjectType:
		if pt, ok := e.EffectiveProperty(name); ok {
			return pt, true
		}
		for _, is := range e.IndexSignatures {
			if is == nil || is.IsMapped {
				return nil, false
			}
			if is.KeyType == types.String || numeric && is.KeyType == types.Number {
				return is.ValueType, true
			}
		}
		return nil, true
	case *types.TypeParameterType:
		if e.Parameter == nil || e.ThisOf != nil || e.Parameter.Constraint == types.Any {
			return nil, false
		}
		if e.Parameter.Constraint == nil {
			return nil, true
		}
		return c.contextualMemberType(e.Parameter.Constraint, key)
	case *types.IntersectionType, *types.UnionType:
		var members []types.Type
		it, isIntersection := e.(*types.IntersectionType)
		if isIntersection {
			members = it.Types
		} else {
			members = e.(*types.UnionType).Types
		}
		var found []types.Type
		for _, m := range members {
			mt, k := c.contextualMemberType(m, key)
			if !k {
				return nil, false
			}
			if mt != nil && (mt != types.Unknown || !isIntersection) {
				found = append(found, mt)
			}
		}
		switch len(found) {
		case 0:
			return nil, true
		case 1:
			return found[0], true
		}
		if isIntersection {
			return &types.IntersectionType{Types: found}, true
		}
		return types.NewUnionType(found...), true
	}
	return nil, false
}

func (c *Checker) markFunctionsUnder(node parser.Node, depth int) {
	functionsUnder(node, depth, c.markParametersContextual)
}

// keepImplicitAny returns a function that makes the parameters of the
// functions in arg contextually typed or implicitly any as they are now.
func (c *Checker) keepImplicitAny(arg parser.Expression) func() {
	if !c.noImplicitAny {
		return func() {}
	}
	pending, settled := map[parser.Node]implicitAnyParam{}, []parser.Node{}
	keep := func(p parser.Node) {
		if implicit, ok := c.implicitAnyParams[p]; ok {
			pending[p] = implicit
		} else {
			settled = append(settled, p)
		}
	}
	functionsUnder(arg, 0, func(params []*parser.Parameter, rest *parser.RestParameter) {
		for _, p := range params {
			keep(p)
		}
		if rest != nil {
			keep(rest)
		}
	})
	return func() {
		for p, implicit := range pending {
			delete(c.contextualParams, p)
			c.implicitAnyParams[p] = implicit
		}
		for _, p := range settled {
			delete(c.implicitAnyParams, p)
		}
	}
}

// functionsUnder calls do with the parameters of the functions node contains
// in the positions a contextual type reaches (see markFunctionsUnder).
func functionsUnder(node parser.Node, depth int, do func(params []*parser.Parameter, rest *parser.RestParameter)) {
	if node == nil || depth > 6 {
		return
	}
	switch n := node.(type) {
	case *parser.ArrowFunctionLiteral:
		do(n.Parameters, n.RestParameter)
	case *parser.FunctionLiteral:
		do(n.Parameters, n.RestParameter)
	case *parser.ShorthandMethod:
		do(n.Parameters, n.RestParameter)
	case *parser.MethodDefinition:
		if n.Value != nil {
			do(n.Value.Parameters, n.Value.RestParameter)
		}
	case *parser.ObjectLiteral:
		for _, prop := range n.Properties {
			functionsUnder(prop.Value, depth+1, do)
		}
	case *parser.ArrayLiteral:
		for _, elem := range n.Elements {
			functionsUnder(elem, depth+1, do)
		}
	case *parser.TernaryExpression:
		functionsUnder(n.Consequence, depth+1, do)
		functionsUnder(n.Alternative, depth+1, do)
	case *parser.InfixExpression:
		// tsc's getContextualTypeForBinaryOperand: `||` and `??` pass the
		// context to both operands, `&&` and `,` only to the right one.
		switch n.Operator {
		case "??", "||":
			functionsUnder(n.Left, depth+1, do)
			functionsUnder(n.Right, depth+1, do)
		case "&&", ",":
			functionsUnder(n.Right, depth+1, do)
		}
	case *parser.TypeAssertionExpression:
		functionsUnder(n.Expression, depth+1, do)
	}
}

// markContextualPrefix marks the parameters of fn that the single signature of
// expected has a counterpart for; those past its end stay implicitly any. It
// reports false when expected is not one signature of fixed length.
func (c *Checker) markContextualPrefix(fn parser.Node, expected types.Type) bool {
	obj, ok := expected.(*types.ObjectType)
	if !ok || len(obj.CallSigs()) != 1 {
		return false
	}
	sig := obj.CallSigs()[0]
	if sig.IsVariadic || sig.RestParameterType != nil {
		return false
	}
	var params []*parser.Parameter
	switch n := fn.(type) {
	case *parser.ArrowFunctionLiteral:
		params = n.Parameters
	case *parser.FunctionLiteral:
		params = n.Parameters
	case *parser.ShorthandMethod:
		params = n.Parameters
	case *parser.MethodDefinition:
		if n.Value != nil {
			params = n.Value.Parameters
		}
	}
	count := len(sig.ParameterTypes)
	if len(params) > 0 && params[0].IsThis {
		count++
	}
	if len(params) <= count {
		return false
	}
	c.markParametersContextual(params[:count], nil)
	return true
}

func (c *Checker) markParametersContextual(params []*parser.Parameter, rest *parser.RestParameter) {
	if c.contextualParams == nil {
		c.contextualParams = make(map[parser.Node]bool)
	}
	for _, p := range params {
		c.contextualParams[p] = true
		delete(c.implicitAnyParams, p) // it may have been checked already
	}
	if rest != nil {
		c.contextualParams[rest] = true
		delete(c.implicitAnyParams, rest)
	}
}

// narrowSearchResult gives `xs.filter(isT)` the type T[], and `xs.find(isT)`
// T | undefined, when the callback is a type predicate (`(x): x is T => ...`),
// as the S-returning overloads of the array methods do.
func (c *Checker) narrowSearchResult(node *parser.CallExpression, result types.Type) types.Type {
	member, ok := node.Function.(*parser.MemberExpression)
	if !ok || len(node.Arguments) == 0 {
		return result
	}
	name := c.extractPropertyName(member.Property)
	if name != "filter" && name != "find" && name != "findLast" {
		return result
	}
	pred := callbackPredicate(node.Arguments[0])
	if pred == nil {
		return result
	}
	if name == "filter" {
		if arr, ok := result.(*types.ArrayType); ok && c.rel.IsAssignable(pred.Type, arr.ElementType) {
			return &types.ArrayType{ElementType: pred.Type}
		}
		return result
	}
	if result != types.Any && c.rel.IsAssignable(types.Undefined, result) && c.rel.IsAssignable(pred.Type, result) {
		return types.NewUnionType(pred.Type, types.Undefined)
	}
	return result
}

// everyGuard is the guard `xs.every(isT)` is on the array xs: `xs is T[]`.
func (c *Checker) everyGuard(call *parser.CallExpression, member *parser.MemberExpression, key string) *TypeGuard {
	if len(call.Arguments) == 0 || c.extractPropertyName(member.Property) != "every" {
		return nil
	}
	receiver := member.Object.GetComputedType()
	pred := callbackPredicate(call.Arguments[0])
	if pred == nil {
		return nil
	}
	var narrowed types.Type = &types.ArrayType{ElementType: pred.Type}
	if types.IsReadonlyArrayLike(receiver) {
		narrowed = &types.ReadonlyType{InnerType: narrowed}
	}
	switch list := stripReadonlyArrays(receiver).(type) {
	case *types.ArrayType:
		if !c.rel.IsAssignable(pred.Type, list.ElementType) {
			return nil
		}
	case *types.TupleType:
		narrowed = types.NewIntersectionType(receiver, narrowed)
	default:
		return nil
	}
	return &TypeGuard{VariableName: key, NarrowedType: narrowed, Predicate: true}
}

// callbackPredicate is the type predicate the function arg returns, on its
// first parameter; nil when there is none.
func callbackPredicate(arg parser.Expression) *types.TypePredicateType {
	callback, ok := arg.GetComputedType().(*types.ObjectType)
	if !ok || len(callback.CallSigs()) == 0 {
		return nil
	}
	sig := callback.CallSigs()[0]
	pred, ok := sig.ReturnType.(*types.TypePredicateType)
	if !ok || pred.Asserts || pred.Type == nil {
		return nil
	}
	if len(sig.ParameterNames) > 0 && sig.ParameterNames[0] != pred.ParameterName {
		return nil
	}
	return pred
}

// intersectionCallSignatures collects the call signatures of an
// intersection's members, in order.
func (c *Checker) intersectionCallSignatures(inter *types.IntersectionType, depth int) []*types.Signature {
	if depth > 8 {
		return nil
	}
	var sigs []*types.Signature
	for _, member := range inter.Types {
		member = types.GetEffectiveType(member)
		if inst, ok := member.(*types.InstantiatedType); ok {
			member = types.GetEffectiveType(inst.Substitute())
		}
		switch m := member.(type) {
		case *types.ObjectType:
			sigs = append(sigs, m.CallSigs()...)
		case *types.IntersectionType:
			sigs = append(sigs, c.intersectionCallSignatures(m, depth+1)...)
		}
	}
	return sigs
}

// hasConflictingDiscriminant reports an intersection TypeScript reduces to
// never: two members give a property disjoint types, one of them a unit type
// (`{ a: "" } & { a: number }`).
func (c *Checker) hasConflictingDiscriminant(inter *types.IntersectionType) bool {
	seen := map[string]types.Type{}
	for _, member := range inter.Types {
		obj, ok := types.GetEffectiveType(member).(*types.ObjectType)
		if !ok {
			continue
		}
		for name, prop := range obj.Props() {
			prev, exists := seen[name]
			if !exists {
				seen[name] = prop
				continue
			}
			if (isUnitType(prev) || isUnitType(prop)) && !c.rel.IsAssignable(prev, prop) && !c.rel.IsAssignable(prop, prev) {
				return true
			}
		}
	}
	return false
}

// typeParamAtTopLevel reports whether t is tp, or a union containing it.
func typeParamAtTopLevel(t types.Type, tp *types.TypeParameter) bool {
	switch tt := t.(type) {
	case *types.TypeParameterType:
		return tt.Parameter == tp
	case *types.UnionType:
		for _, m := range tt.Types {
			if typeParamAtTopLevel(m, tp) {
				return true
			}
		}
	case *types.ConditionalType:
		return typeParamAtTopLevel(tt.TrueType, tp) || typeParamAtTopLevel(tt.FalseType, tp)
	case *types.IntersectionType:
		return slices.ContainsFunc(tt.Types, func(m types.Type) bool { return typeParamAtTopLevel(m, tp) })
	}
	return false
}

// keepsLiteralCandidate is tsc's getCovariantInference widening rule for a
// literal candidate of tp inferred at paramType: it is widened when inferred
// directly for a parameter typed tp, unless tp is a top-level return type and
// is not fixed early by a callback parameter. Literals nested in an array or
// tuple parameter come from declared types and are kept.
func (c *Checker) keepsLiteralCandidate(tp *types.TypeParameter, paramType types.Type) bool {
	if paramType != c.inferTopParam {
		switch c.inferTopParam.(type) {
		case *types.ArrayType, *types.TupleType, *types.ReadonlyType:
			return true
		}
		return false
	}
	if !typeParamAtTopLevel(c.inferSig.ReturnType, tp) {
		return false
	}
	params := append([]types.Type(nil), c.inferSig.ParameterTypes...)
	if c.inferSig.RestParameterType != nil {
		params = append(params, c.inferSig.RestParameterType)
	}
	for _, p := range params {
		if fn, ok := p.(*types.ObjectType); ok {
			for _, cs := range fn.CallSigs() {
				for _, pt := range cs.ParameterTypes {
					if c.typeContainsTypeParameter(pt) {
						return false
					}
				}
			}
		}
	}
	return true
}

// sameTypeParameter reports whether a and p, when either is a type
// parameter, are the same one: typesEqual matches them by name, which pairs
// a caller's TResult with a callee's own TResult.
func sameTypeParameter(a, p types.Type) bool {
	at, aok := a.(*types.TypeParameterType)
	pt, pok := p.(*types.TypeParameterType)
	if !aok && !pok {
		return true
	}
	return aok && pok && at.Parameter == pt.Parameter
}

// nakedTypeParamUnion returns the one naked type parameter of u and its other
// members, when those mention no type parameter.
func (c *Checker) nakedTypeParamUnion(u *types.UnionType) (*types.TypeParameterType, []types.Type) {
	var tp *types.TypeParameterType
	var fixed []types.Type
	for _, m := range u.Types {
		if t, ok := m.(*types.TypeParameterType); ok {
			if tp != nil {
				return nil, nil
			}
			tp = t
			continue
		}
		if c.typeContainsTypeParameter(m) {
			return nil, nil
		}
		// Promise<T>: the type arguments of an instantiation name it too.
		if inst, ok := m.(*types.InstantiatedType); ok && slices.ContainsFunc(inst.TypeArguments, c.typeContainsTypeParameter) {
			return nil, nil
		}
		fixed = append(fixed, m)
	}
	if len(fixed) == 0 {
		return nil, nil
	}
	return tp, fixed
}

// indexedAccessUnion is nakedTypeParamUnion for a union whose one generic
// member is an indexed access.
func (c *Checker) indexedAccessUnion(u *types.UnionType) (*types.IndexedAccessType, []types.Type) {
	var ia *types.IndexedAccessType
	var fixed []types.Type
	for _, m := range u.Types {
		// An indexed access left unresolved is generic.
		if t, ok := m.(*types.IndexedAccessType); ok {
			if ia != nil {
				return nil, nil
			}
			ia = t
			continue
		}
		if c.typeContainsTypeParameter(m) {
			return nil, nil
		}
		fixed = append(fixed, m)
	}
	if len(fixed) == 0 {
		return nil, nil
	}
	return ia, fixed
}

// boundedByInferred is solution with each type parameter of sig still to be
// inferred whose constraint mentions inferred ones replaced by one with that
// constraint instantiated: the callbacks in an argument for R extends
// Record<string, Reducer<S>> take the S already found. It is nil when there
// is none.
func (c *Checker) boundedByInferred(sig *types.Signature, solution map[*types.TypeParameter]types.Type) map[*types.TypeParameter]types.Type {
	var bounded map[*types.TypeParameter]types.Type
	for _, tp := range sig.TypeParameters {
		if _, solved := solution[tp]; solved || tp.Constraint == nil {
			continue
		}
		constraint := c.constraintOf(tp)
		if constraint == nil || !types.MentionsAnyTypeParameter(constraint, solution) {
			continue
		}
		cp := *tp
		cp.Constraint = c.substituteTypeParameters(&types.Signature{ParameterTypes: []types.Type{constraint}}, solution).ParameterTypes[0]
		if bounded == nil {
			bounded = maps.Clone(solution)
		}
		bounded[tp] = &types.TypeParameterType{Parameter: &cp}
	}
	return bounded
}

// constrainedTypeParams maps each type parameter with a literal-like
// constraint to that constraint.
func constrainedTypeParams(tps []*types.TypeParameter) map[*types.TypeParameter]types.Type {
	m := map[*types.TypeParameter]types.Type{}
	for _, tp := range tps {
		if tp != nil && tp.Constraint != nil && hasPrimitiveConstraint(tp.Constraint) {
			m[tp] = tp.Constraint
		}
	}
	return m
}

// isAnyConstrainedAccess reports whether t is an indexed access into a type
// parameter that its base constraint makes any.
func (c *Checker) isAnyConstrainedAccess(t types.Type) bool {
	ia, ok := t.(*types.IndexedAccessType)
	return ok && c.baseConstraint(ia, 0) == types.Any
}

// isUntypedCallTarget reports whether a value without signatures may still be
// called or constructed, untyped: tsc allows it when the type is assignable
// to the global Function interface.
func (c *Checker) isUntypedCallTarget(t types.Type) bool {
	obj, ok := t.(*types.ObjectType)
	if !ok || len(obj.CallSigs()) > 0 || len(obj.ConstructSigs()) > 0 {
		return false
	}
	if obj.IsFunctionInterface {
		return true
	}
	fn, ok := c.env.ResolveType("Function")
	return ok && fn != nil && c.rel.IsAssignable(obj, fn)
}

// isContextSensitiveArg reports whether arg takes types from its contextual
// type: a function with an untyped parameter, alone or in an object or
// array literal.
func (c *Checker) isContextSensitiveArg(arg parser.Expression) bool {
	switch a := arg.(type) {
	case *parser.ArrowFunctionLiteral, *parser.FunctionLiteral, *parser.ShorthandMethod, *parser.MethodDefinition:
		return c.isContextSensitiveFunction(arg)
	case *parser.ObjectLiteral:
		for _, prop := range a.Properties {
			if prop != nil && prop.Value != nil && c.isContextSensitiveArg(prop.Value) {
				return true
			}
		}
	case *parser.ArrayLiteral:
		for _, el := range a.Elements {
			if el != nil && c.isContextSensitiveArg(el) {
				return true
			}
		}
	}
	return false
}

// parameterTypeAt is the type sig gives its i-th argument: a parameter's,
// or the rest parameter's element type.
func parameterTypeAt(sig *types.Signature, i int) types.Type {
	if sig == nil {
		return nil
	}
	if i < len(sig.ParameterTypes) && !(sig.IsVariadic && i == len(sig.ParameterTypes)-1 && sig.RestParameterType != nil && len(sig.ParameterTypes) > 0 && sig.ParameterTypes[i] == sig.RestParameterType) {
		return sig.ParameterTypes[i]
	}
	if sig.IsVariadic && sig.RestParameterType != nil {
		if arr, ok := sig.RestParameterType.(*types.ArrayType); ok {
			return arr.ElementType
		}
		return sig.RestParameterType
	}
	return nil
}

func isTemplateExpression(n parser.Expression) bool {
	_, ok := n.(*parser.TemplateLiteral)
	return ok
}

// elementContext is the type the array or tuple type t gives its element at i.
func elementContext(t types.Type, i int) types.Type {
	switch tt := contextArray(t).(type) {
	case *types.TupleType:
		return tupleElementAt(tt, i)
	case *types.ArrayType:
		return tt.ElementType
	}
	return nil
}

// withReturned is the context t of an array literal with the type parameters
// that solved does not fix as fromReturn, the type the call is expected to
// have, implies them: `const m: Map<string, Fn> = new Map([["a", x => x]])`.
func (c *Checker) withReturned(t types.Type, fromReturn map[string]types.Type, solved map[*types.TypeParameter]types.Type) types.Type {
	open := maps.Clone(fromReturn)
	for tp := range solved {
		delete(open, tp.Name)
	}
	if len(open) == 0 {
		return t
	}
	return c.substituteTypes(t, open)
}

// takesElements reports whether an array literal for a parameter of type t
// infers from its elements: t is a type parameter or a list or iterable of one.
func takesElements(t types.Type) bool {
	return isBareTypeParameter(t) || isBareTypeParameter(elementContext(t, 0)) || isBareTypeParameter(iterableElementContext(t))
}

// takesPairContext reports whether the argument arg, a literal or a call,
// makes tuples only because param, a list or iterable of them, is its context.
func takesPairContext(arg parser.Expression, param types.Type) bool {
	switch e := arg.(type) {
	case *parser.ArrayLiteral:
		if len(e.Elements) == 0 {
			return false
		}
	case *parser.CallExpression, *parser.TernaryExpression:
	default:
		if chainedCall(arg) == nil {
			return false
		}
	}
	if param == nil {
		return false
	}
	element := elementContext(param, 0)
	if element == nil {
		element = iterableElementContext(param)
	}
	_, isTuple := contextArray(element).(*types.TupleType)
	return isTuple
}

// contextArray is t as the context of an array literal: the mutable form of a
// readonly array, without the null and undefined of an optional one.
func contextArray(t types.Type) types.Type {
	if _, isUnion := t.(*types.UnionType); isUnion {
		t = types.RemoveNullishTypes(t)
	}
	return stripReadonlyArrays(t)
}

// isArrayContext reports whether t is an array or tuple type, readonly or
// not, nullable or not.
func isArrayContext(t types.Type) bool {
	switch contextArray(t).(type) {
	case *types.TupleType, *types.ArrayType:
		return true
	}
	return false
}

func isObjectOrArrayLiteral(node parser.Expression) bool {
	_, isObject := node.(*parser.ObjectLiteral)
	return isObject || isArrayLiteralNode(node)
}

func isArrayLiteralNode(n parser.Expression) bool {
	_, ok := n.(*parser.ArrayLiteral)
	return ok
}

// withReturnContextInferences gives a callback's contextual signature the
// return type the call's expected type implies, as tsc's returnMapper does:
// `const t: R<string> = run(() => [undefined, "x"])` types the returned
// literal by R<string>. Only the return type is instantiated (the
// callback's parameters are not typed by it), and only type parameters
// solved does not already fix.
func (c *Checker) withReturnContextInferences(callNode *parser.CallExpression, genericSig *types.Signature, solved map[*types.TypeParameter]types.Type, paramType types.Type) types.Type {
	expected := c.returnContexts[callNode]
	if expected == nil || expected == types.Any || genericSig.ReturnType == nil {
		return paramType
	}
	fn, ok := types.RemoveNullUndefined(paramType).(*types.ObjectType)
	if !ok || len(fn.CallSigs()) != 1 || len(fn.Props()) > 0 {
		return paramType
	}
	sig := fn.CallSigs()[0]
	if sig.ReturnType == nil {
		return paramType
	}
	subst := map[string]types.Type{}
	for tp, t := range c.inferFromReturnType(genericSig, expected) {
		// (Not those of a method met on the way: a Promise's then has a
		// TResult1 too.)
		if _, fixed := solved[tp]; !fixed && t != nil && t != types.Any && containsTypeParameter(genericSig.TypeParameters, tp) {
			subst[tp.Name] = t
		}
	}
	if len(subst) == 0 {
		return paramType
	}
	// The inferences from the return type are the callback's context, its
	// parameters' included: tsc makes them (at ReturnType priority) before
	// fixing the type parameters a context-sensitive argument's parameters
	// mention, so with nothing else inferred they type those parameters
	// (`observable((observer) => ...)` returned as Observable<V, E>).
	changed := false
	cp := *sig
	ret := c.substituteTypes(sig.ReturnType, subst)
	if ret != sig.ReturnType {
		cp.ReturnType = ret
		changed = true
	}
	var params []types.Type
	for i, p := range sig.ParameterTypes {
		if np := c.substituteTypes(p, subst); np != p {
			if params == nil {
				params = append([]types.Type(nil), sig.ParameterTypes...)
			}
			params[i] = np
		}
	}
	if params != nil {
		cp.ParameterTypes = params
		changed = true
	}
	if sig.RestParameterType != nil {
		if rp := c.substituteTypes(sig.RestParameterType, subst); rp != sig.RestParameterType {
			cp.RestParameterType = rp
			changed = true
		}
	}
	if !changed {
		return paramType
	}
	return types.NewObjectType().WithCallSignature(&cp)
}

// calleeReceiver is the object a call passes as `this`: the one its callee is
// read from, through `!` and type assertions (tsc's getThisArgumentOfCall).
func calleeReceiver(callee parser.Expression) parser.Expression {
	switch fn := parser.UnwrapTypeAssertions(callee).(type) {
	case *parser.MemberExpression:
		return fn.Object
	case *parser.IndexExpression:
		return fn.Left
	case *parser.ChainBase:
		return fn.Receiver
	}
	return nil
}

// checkCallThisContext is tsc's check of a call's this argument against the
// signature's explicit `this` parameter (TS2684): the receiver of a method
// call, void for a plain call.
// FIXME: only a single non-generic call signature is checked; overloads,
// unions of signatures and generic this types are not.
func (c *Checker) checkCallThisContext(node *parser.CallExpression, callee types.Type, receiver types.Type) {
	fn, ok := callee.(*types.ObjectType)
	if !ok || len(fn.CallSigs()) != 1 {
		return
	}
	sig := fn.CallSigs()[0]
	if sig.ThisType == nil || sig.ThisType == types.Void || len(sig.TypeParameters) > 0 || c.typeContainsTypeParameter(sig.ThisType) {
		return
	}
	var errorNode parser.Node = node
	thisArg := receiver
	if object := calleeReceiver(node.Function); object != nil {
		errorNode = object
		if _, isSuper := object.(*parser.SuperExpression); isSuper && c.currentThisType != nil {
			thisArg = c.currentThisType
		}
	} else {
		thisArg = types.Void
	}
	if thisArg == nil || thisArg == types.Any || c.typeContainsTypeParameter(thisArg) {
		return
	}
	if c.isAssignableWithExpansion(thisArg, sig.ThisType) {
		return
	}
	c.addErrorAtStart(errorNode, errors.TS2684, fmt.Sprintf("The 'this' context of type '%s' is not assignable to method's 'this' of type '%s'.", thisArg.String(), sig.ThisType.String()))
}

// substituteThis substitutes into a signature's `this` parameter type, which
// is absent (nil) for most signatures.
func substituteThis(thisType types.Type, substitute func(types.Type) types.Type) types.Type {
	if thisType == nil {
		return nil
	}
	return substitute(thisType)
}
