package checker

import (
	"fmt"
	"strings"

	"github.com/nooga/paserati/pkg/errors"
	"github.com/nooga/paserati/pkg/parser"
	"github.com/nooga/paserati/pkg/types"
	"github.com/nooga/paserati/pkg/vm"
)

// TypeGuard represents a detected type guard pattern
type TypeGuard struct {
	VariableName             string            // The variable being narrowed (e.g., "x" or "this.value" or "obj.prop")
	NarrowedType             types.Type        // The type it's narrowed to (e.g., types.String)
	IsNegated                bool              // true for !== checks, false for === checks
	DiscriminantProp         string            // For discriminated unions: the property being checked (e.g., "kind")
	DiscriminantValue        types.Type        // For discriminated unions: the value being compared (e.g., literal "num")
	OptionalChainingBaseExpr parser.Expression // For optional chaining guards: the base object expression (e.g., "opts" in "opts?.prop")
	Instanceof               bool              // an instanceof guard: members narrow by derivation, not assignability
	Predicate                bool              // a type predicate call: the false branch drops members assignable to NarrowedType
	Also                     *TypeGuard        // a second narrowing the same condition implies (`x.p === undefined` also discriminates x)
}

type typePredicateSignature struct {
	predicate *types.TypePredicateType
	signature *types.Signature
}

// extractTypePredicateFromType checks if a type has call signatures with a type predicate return type.
// Returns the TypePredicateType and its signature if found, nil otherwise.
func extractTypePredicateFromType(functionType types.Type) *typePredicateSignature {
	if objType, ok := functionType.(*types.ObjectType); ok {
		for _, sig := range objType.CallSigs() {
			if predType, ok := sig.ReturnType.(*types.TypePredicateType); ok {
				return &typePredicateSignature{predicate: predType, signature: sig}
			}
		}
	}
	return nil
}

func predicateArgumentIndex(predSig *typePredicateSignature, argCount int) int {
	if predSig == nil || predSig.predicate == nil || predSig.signature == nil {
		return -1
	}
	for i, name := range predSig.signature.ParameterNames {
		if i >= argCount {
			break
		}
		if name == predSig.predicate.ParameterName {
			return i
		}
	}
	if predSig.predicate.ParameterName != "" && argCount == 1 {
		return 0
	}
	return -1
}

// isMemberOrOptionalChaining checks if an expression is a MemberExpression or OptionalChainingExpression
func isMemberOrOptionalChaining(expr parser.Expression) bool {
	switch expr.(type) {
	case *parser.MemberExpression, *parser.IndexExpression, *parser.OptionalChainingExpression:
		return true
	}
	return false
}

// extractOptionalChainingBase returns the base object expression if the expression is
// an OptionalChainingExpression, or nil otherwise. This is used to back-propagate
// narrowing to the base object (e.g., narrowing "opts" when "opts?.prop !== undefined").
func extractOptionalChainingBase(expr parser.Expression) parser.Expression {
	if optChain, ok := expr.(*parser.OptionalChainingExpression); ok {
		return optChain.Object
	}
	return nil
}

// expressionToNarrowingKey converts an expression to a string key for narrowing.
// Supports identifiers (e.g., "x") and member expressions (e.g., "this.value", "obj.prop").
func expressionToNarrowingKey(expr parser.Expression) string {
	switch e := expr.(type) {
	case *parser.Identifier:
		return e.Value
	case *parser.ThisExpression:
		return "this"
	case *parser.SuperExpression:
		return "super"
	case *parser.MemberExpression:
		// Recursively build the key for nested member expressions
		objectKey := expressionToNarrowingKey(e.Object)
		debugPrintf("// [expressionToNarrowingKey] MemberExpr: objectKey=%s, objectType=%T\n", objectKey, e.Object)
		if objectKey == "" {
			return ""
		}
		// Only handle simple property access (not computed properties like obj[expr])
		if propIdent, ok := e.Property.(*parser.Identifier); ok {
			return objectKey + "." + propIdent.Value
		}
		return ""
	case *parser.IndexExpression:
		objectKey := expressionToNarrowingKey(e.Left)
		if objectKey == "" {
			return ""
		}
		if stringIndex, ok := e.Index.(*parser.StringLiteral); ok {
			return objectKey + "." + stringIndex.Value
		}
		return ""
	case *parser.AssignmentExpression:
		if e.Operator == "=" {
			return expressionToNarrowingKey(e.Left)
		}
		return ""
	case *parser.OptionalChainingExpression:
		// Treat opts?.prop the same as opts.prop for narrowing key purposes
		objectKey := expressionToNarrowingKey(e.Object)
		if objectKey == "" {
			return ""
		}
		if propIdent, ok := e.Property.(*parser.Identifier); ok {
			return objectKey + "." + propIdent.Value
		}
		return ""
	default:
		debugPrintf("// [expressionToNarrowingKey] Unsupported expression type: %T\n", expr)
		return ""
	}
}

// detectTypeGuard analyzes a condition expression to detect type guard patterns like:
// typeof x === "string"
// typeof obj === "number"
// x === "foo" (literal narrowing)
// "bar" === y (literal narrowing)
// isString(x) (type predicate function calls)
// x && typeof x === "object" (compound conditions)
func (c *Checker) detectTypeGuard(condition parser.Expression) *TypeGuard {
	// Handle ! prefix: unwrap and flip IsNegated
	if prefixExpr, ok := condition.(*parser.PrefixExpression); ok && prefixExpr.Operator == "!" {
		guard := c.detectTypeGuard(prefixExpr.Right)
		if guard != nil {
			guard.IsNegated = !guard.IsNegated
			return guard
		}
		if ident, ok := prefixExpr.Right.(*parser.Identifier); ok {
			if guard := c.falsyNullishGuard(ident.Value); guard != nil {
				return guard
			}
		}
		if member, ok := prefixExpr.Right.(*parser.MemberExpression); ok {
			if guard := c.falsyDiscriminantGuard(member); guard != nil {
				return guard
			}
		}
	}

	// Pattern 0: Type predicate function calls like isString(x) or Array.isArray(x)
	if callExpr, ok := condition.(*parser.CallExpression); ok {
		// A method declared `this is T` narrows its receiver: x.isT().
		if memberFunc, ok := callExpr.Function.(*parser.MemberExpression); ok {
			if key := expressionToNarrowingKey(memberFunc.Object); key != "" {
				functionType := callExpr.Function.GetComputedType()
				if functionType == nil {
					if objType := memberFunc.Object.GetComputedType(); objType != nil {
						if obj, ok := c.rel.GetWidenedType(objType).(*types.ObjectType); ok {
							functionType, _ = obj.EffectiveProperty(c.extractPropertyName(memberFunc.Property))
						}
					}
				}
				if predSig := extractTypePredicateFromType(functionType); predSig != nil && predSig.predicate.ParameterName == "this" && predSig.predicate.Type != nil {
					return &TypeGuard{
						VariableName: key,
						NarrowedType: predSig.predicate.Type,
						Predicate:    !predSig.predicate.Asserts,
					}
				}
			}
		}
		if len(callExpr.Arguments) > 0 {
			// Resolve the function's type — try computed type, then environment
			functionType := callExpr.Function.GetComputedType()

			// For simple identifier calls like isString(x)
			if funcIdent, ok := callExpr.Function.(*parser.Identifier); ok {
				if envType, _, found := c.env.Resolve(funcIdent.Value); found {
					if envType != functionType {
						functionType = envType
					}
				}
			}

			// For member expression calls like Array.isArray(x) — resolve the
			// property type from the object (e.g., Array's "isArray" property)
			if memberFunc, ok := callExpr.Function.(*parser.MemberExpression); ok {
				c.visit(memberFunc.Object)
				objType := memberFunc.Object.GetComputedType()
				if objType != nil {
					propName := c.extractPropertyName(memberFunc.Property)
					if widened, ok := c.rel.GetWidenedType(objType).(*types.ObjectType); ok {
						if propType, exists := widened.Props()[propName]; exists {
							functionType = propType
						}
					}
				}
			}

			if functionType != nil {
				if predSig := extractTypePredicateFromType(functionType); predSig != nil {
					argIndex := predicateArgumentIndex(predSig, len(callExpr.Arguments))
					if argIndex >= 0 {
						arg := callExpr.Arguments[argIndex]
						argKey := expressionToNarrowingKey(arg)
						if argKey != "" {
							guard := &TypeGuard{
								VariableName: argKey,
								NarrowedType: predSig.predicate.Type,
								IsNegated:    false,
								Predicate:    !predSig.predicate.Asserts,
							}
							guard.OptionalChainingBaseExpr = extractOptionalChainingBase(arg)
							return guard
						}
					}
				}
			}
		}
	}

	// Look for infix comparison patterns
	if infix, ok := condition.(*parser.InfixExpression); ok {
		isPositive := infix.Operator == "===" || infix.Operator == "=="
		isNegative := infix.Operator == "!==" || infix.Operator == "!="

		if isPositive || isNegative {

			// A predicate call compared with a boolean literal:
			// `isObject(o) === false` narrows like `!isObject(o)`.
			for _, side := range [][2]parser.Expression{{infix.Left, infix.Right}, {infix.Right, infix.Left}} {
				lit, isBool := side[1].(*parser.BooleanLiteral)
				if _, isCall := side[0].(*parser.CallExpression); !isBool || !isCall {
					continue
				}
				if guard := c.detectTypeGuard(side[0]); guard != nil && guard.Predicate {
					if lit.Value == isNegative {
						guard.IsNegated = !guard.IsNegated
					}
					return guard
				}
			}

			// Pattern 1: typeof <expression> === "literal"
			// Now supports both identifiers (x) and member expressions (this.value, obj.prop)
			if typeofExpr, ok := infix.Left.(*parser.TypeofExpression); ok {
				narrowingKey := expressionToNarrowingKey(typeofExpr.Operand)
				debugPrintf("// [detectTypeGuard] typeof check detected, operand type: %T, key: %s\n", typeofExpr.Operand, narrowingKey)
				if narrowingKey != "" {
					if typeString, ok := staticStringLiteralValue(infix.Right); ok {
						narrowedType := typeFromTypeofString(typeString)
						if narrowedType == nil {
							return nil
						}

						return &TypeGuard{
							VariableName: narrowingKey,
							NarrowedType: narrowedType,
							IsNegated:    isNegative,
						}
					}
				}
			}
			// Reversed typeof check: "string" === typeof x
			if typeofExpr, ok := infix.Right.(*parser.TypeofExpression); ok {
				narrowingKey := expressionToNarrowingKey(typeofExpr.Operand)
				if narrowingKey != "" {
					if typeString, ok := staticStringLiteralValue(infix.Left); ok {
						narrowedType := typeFromTypeofString(typeString)
						if narrowedType == nil {
							return nil
						}
						return &TypeGuard{
							VariableName: narrowingKey,
							NarrowedType: narrowedType,
							IsNegated:    isNegative,
						}
					}
				}
			}

			// Pattern 2: identifier === literal (e.g., x === "foo"), also for
			// the identifier assigned in the comparison: (x = f()) !== null
			guardLeft := infix.Left
			if assign, isAssign := guardLeft.(*parser.AssignmentExpression); isAssign && assign.Operator == "=" {
				guardLeft = assign.Left
			}
			if ident, ok := guardLeft.(*parser.Identifier); ok {
				if narrowedType := c.literalToType(infix.Right); narrowedType != nil {
					// For loose equality (== null), narrow both null and undefined
					isLoose := infix.Operator == "==" || infix.Operator == "!="
					if isLoose && (narrowedType == types.Null || narrowedType == types.Undefined) {
						narrowedType = types.NewUnionType(types.Null, types.Undefined)
					}
					return &TypeGuard{
						VariableName: ident.Value,
						NarrowedType: narrowedType,
						IsNegated:    isNegative,
						Also:         c.destructuredDiscriminantGuard(ident, narrowedType, isNegative),
					}
				}
			}

			// Pattern 3: literal === identifier (e.g., "foo" === x)
			if ident, ok := infix.Right.(*parser.Identifier); ok {
				if narrowedType := c.literalToType(infix.Left); narrowedType != nil {
					// For loose equality (== null), narrow both null and undefined
					isLoose := infix.Operator == "==" || infix.Operator == "!="
					if isLoose && (narrowedType == types.Null || narrowedType == types.Undefined) {
						narrowedType = types.NewUnionType(types.Null, types.Undefined)
					}
					return &TypeGuard{
						VariableName: ident.Value,
						NarrowedType: narrowedType,
						IsNegated:    isNegative,
						Also:         c.destructuredDiscriminantGuard(ident, narrowedType, isNegative),
					}
				}
			}

			// Pattern 3.5a: memberExpr === null/undefined (direct member expression narrowing)
			// e.g., this._tools === null narrows this._tools to null
			// Also handles optional chaining: opts?.prop === undefined
			// Must come BEFORE discriminated union to handle null/undefined checks directly
			if isMemberOrOptionalChaining(infix.Left) {
				if narrowedType := c.literalToType(infix.Right); narrowedType != nil {
					if narrowedType == types.Null || narrowedType == types.Undefined {
						key := expressionToNarrowingKey(infix.Left)
						if key != "" {
							isLoose := infix.Operator == "==" || infix.Operator == "!="
							if isLoose {
								narrowedType = types.NewUnionType(types.Null, types.Undefined)
							}
							if checkerDebug {
								debugPrintf("// [detectTypeGuard] Direct member narrowing: %s === %s\n",
									key, narrowedType.String())
							}
							return &TypeGuard{
								VariableName:             key,
								NarrowedType:             narrowedType,
								IsNegated:                isNegative,
								OptionalChainingBaseExpr: extractOptionalChainingBase(infix.Left),
								Also:                     c.nullishDiscriminantGuard(infix.Left, narrowedType, isNegative),
							}
						}
					}
				}
			}
			// Also reversed: null/undefined === memberExpr
			if isMemberOrOptionalChaining(infix.Right) {
				if narrowedType := c.literalToType(infix.Left); narrowedType != nil {
					if narrowedType == types.Null || narrowedType == types.Undefined {
						key := expressionToNarrowingKey(infix.Right)
						if key != "" {
							isLoose := infix.Operator == "==" || infix.Operator == "!="
							if isLoose {
								narrowedType = types.NewUnionType(types.Null, types.Undefined)
							}
							return &TypeGuard{
								VariableName:             key,
								NarrowedType:             narrowedType,
								IsNegated:                isNegative,
								OptionalChainingBaseExpr: extractOptionalChainingBase(infix.Right),
								Also:                     c.nullishDiscriminantGuard(infix.Right, narrowedType, isNegative),
							}
						}
					}
				}
			}

			// Pattern 3.5b: member.property === literal (discriminated union narrowing)
			// e.g., expr.kind === "num" narrows expr to the union member where kind is "num"
			if memberExpr, ok := infix.Left.(*parser.MemberExpression); ok {
				if propIdent, ok := memberExpr.Property.(*parser.Identifier); ok {
					if discriminantValue := c.literalToType(infix.Right); discriminantValue != nil {
						baseKey := expressionToNarrowingKey(memberExpr.Object)
						if baseKey != "" {
							if checkerDebug {
								debugPrintf("// [detectTypeGuard] Discriminated union pattern: %s.%s === %s\n",
									baseKey, propIdent.Value, discriminantValue.String())
							}
							return &TypeGuard{
								VariableName:      baseKey,
								NarrowedType:      nil, // Will be computed during narrowing
								IsNegated:         isNegative,
								DiscriminantProp:  propIdent.Value,
								DiscriminantValue: discriminantValue,
							}
						}
					}
				}
			}

			// Pattern 3.6: literal === member.property (discriminated union, reversed)
			if memberExpr, ok := infix.Right.(*parser.MemberExpression); ok {
				if propIdent, ok := memberExpr.Property.(*parser.Identifier); ok {
					if discriminantValue := c.literalToType(infix.Left); discriminantValue != nil {
						baseKey := expressionToNarrowingKey(memberExpr.Object)
						if baseKey != "" {
							if checkerDebug {
								debugPrintf("// [detectTypeGuard] Discriminated union pattern (reversed): %s === %s.%s\n",
									discriminantValue.String(), baseKey, propIdent.Value)
							}
							return &TypeGuard{
								VariableName:      baseKey,
								NarrowedType:      nil, // Will be computed during narrowing
								IsNegated:         isNegative,
								DiscriminantProp:  propIdent.Value,
								DiscriminantValue: discriminantValue,
							}
						}
					}
				}
			}
		}

		// Pattern 4: "property" in identifier (e.g., "foo" in obj)
		if infix.Operator == "in" {
			if propName, ok := staticStringLiteralValue(infix.Left); ok {
				if narrowingKey := expressionToNarrowingKey(infix.Right); narrowingKey != "" {
					// Create a property existence marker
					return &TypeGuard{
						VariableName: narrowingKey,
						NarrowedType: &types.PropertyExistenceMarker{PropertyName: propName},
						IsNegated:    false,
					}
				}
			}
			// Also handle Symbol in identifier (e.g., symbol in obj)
			if ident, ok := infix.Right.(*parser.Identifier); ok {
				// For symbol properties, we need to check if the left side is a symbol
				// For now, we'll create a general property existence check
				return &TypeGuard{
					VariableName: ident.Value,
					NarrowedType: &types.PropertyExistenceMarker{PropertyName: "[[Symbol]]"},
					IsNegated:    false,
				}
			}
		}

		// Pattern 5: reference instanceof Constructor (date instanceof Date,
		// o.headers instanceof Headers)
		if infix.Operator == "instanceof" {
			if key := expressionToNarrowingKey(infix.Left); key != "" {
				if constructorIdent, ok := infix.Right.(*parser.Identifier); ok {
					// Special cases for built-in types
					switch constructorIdent.Value {
					case "Array":
						return &TypeGuard{
							VariableName: key,
							NarrowedType: &types.ArrayType{ElementType: types.Any},
							IsNegated:    false,
						}
					case "Object":
						return &TypeGuard{
							VariableName: key,
							NarrowedType: &types.ObjectTypeMarker{},
							IsNegated:    false,
							Instanceof:   true,
						}
					default:
						// Generic constructor lookup: resolve the constructor from the environment
						// and use its call/construct signature return type as the narrowed type
						if ctorType, _, found := c.env.Resolve(constructorIdent.Value); found {
							// A generic class narrows to its instance type with
							// every type argument any (tsc's prototype type, C<any>).
							if gt, isGeneric := ctorType.(*types.GenericType); isGeneric && len(gt.TypeParameters) > 0 {
								args := make([]types.Type, len(gt.TypeParameters))
								for i := range args {
									args[i] = types.Any
								}
								ctorType = c.instantiateGenericType(gt, args, nil)
							}
							if objType, ok := ctorType.(*types.ObjectType); ok {
								// Prefer ConstructSignatures, fall back to CallSignatures
								if len(objType.ConstructSigs()) > 0 {
									instanceType := objType.ConstructSigs()[0].ReturnType
									if instanceType != nil {
										return &TypeGuard{
											VariableName: key,
											NarrowedType: instanceType,
											IsNegated:    false,
											Instanceof:   true,
										}
									}
								}
								if len(objType.CallSigs()) > 0 {
									instanceType := objType.CallSigs()[0].ReturnType
									// Don't narrow to void (ES5 constructor functions return void)
									if instanceType != nil && instanceType != types.Void {
										return &TypeGuard{
											VariableName: key,
											NarrowedType: instanceType,
											IsNegated:    false,
										}
									}
								}
							}
						}
					}
				}
			}
		}
	}
	return nil
}

func typeFromTypeofString(typeString string) types.Type {
	switch typeString {
	case "string":
		return types.String
	case "number":
		return types.Number
	case "boolean":
		return types.Boolean
	case "object":
		return &types.ObjectTypeMarker{}
	case "function":
		return &types.ObjectType{
			CallSignatures: []*types.Signature{
				{
					ParameterTypes: []types.Type{},
					ReturnType:     types.Any,
					OptionalParams: []bool{},
					IsVariadic:     false,
				},
			},
		}
	case "undefined":
		return types.Undefined
	default:
		return nil
	}
}

// isTypeofFunctionMarker reports whether t is the guard type of
// `typeof x === "function"` (see typeFromTypeofString).
func isTypeofFunctionMarker(t types.Type) bool {
	obj, ok := t.(*types.ObjectType)
	if !ok || len(obj.Properties) > 0 || len(obj.CallSignatures) != 1 || len(obj.ConstructSignatures) > 0 {
		return false
	}
	sig := obj.CallSignatures[0]
	return len(sig.ParameterTypes) == 0 && !sig.IsVariadic && sig.ReturnType == types.Any && len(sig.TypeParameters) == 0
}

// typeofFunctionNarrowed is the type `typeof x === "function"` narrows a
// reference of type t to, as tsc computes it: callable members are kept,
// unknown and non-callable object types become the global Function type, and
// any stays any. nil when the guard narrows t to never or t is unknown here.
func (c *Checker) typeofFunctionNarrowed(t types.Type) types.Type {
	if t == nil || t == types.Any {
		return t
	}
	fn, _ := c.env.ResolveType("Function")
	var walk func(m types.Type) types.Type
	walk = func(m types.Type) types.Type {
		switch mt := c.resolveTypeAlias(m).(type) {
		case *types.UnionType:
			var kept []types.Type
			for _, u := range mt.Types {
				if k := walk(u); k != nil {
					kept = append(kept, k)
				}
			}
			if len(kept) == 0 {
				return nil
			}
			return types.NewUnionType(kept...)
		case *types.ObjectType:
			if mt.IsCallable() || len(mt.ConstructSignatures) > 0 || mt.IsFunctionInterface {
				return m
			}
			if types.IsEmptyObjectType(mt) && fn != nil {
				return fn
			}
			return nil
		case *types.TypeParameterType:
			if fn != nil {
				return types.NewIntersectionType(m, fn)
			}
			return nil
		}
		if (m == types.Unknown || isObjectMarker(m)) && fn != nil {
			return fn
		}
		return nil
	}
	return walk(t)
}

// literalToType converts a literal expression to its corresponding literal type
func (c *Checker) literalToType(expr parser.Expression) types.Type {
	switch lit := expr.(type) {
	case *parser.StringLiteral:
		return &types.LiteralType{Value: vm.NewString(lit.Value)}
	case *parser.TemplateLiteral:
		if value, ok := staticStringLiteralValue(lit); ok {
			return &types.LiteralType{Value: vm.NewString(value)}
		}
		return nil
	case *parser.NumberLiteral:
		return &types.LiteralType{Value: vm.NumberValue(lit.Value)}
	case *parser.BooleanLiteral:
		return &types.LiteralType{Value: vm.BooleanValue(lit.Value)}
	case *parser.NullLiteral:
		return types.Null
	case *parser.UndefinedLiteral:
		return types.Undefined
	case *parser.Identifier:
		// A unique symbol const (`const sym = Symbol()`) is a unit type too.
		// FIXME: unique symbol types are not modelled; it narrows as symbol.
		if c.env.ResolveBindingKind(lit.Value) == BindingUniqueSymbol {
			return types.Symbol
		}
		// FIXME: an imported symbol const is not known to be unique (the
		// export carries only `symbol`); one that is symbol-typed is taken as
		// the unit type it most likely is.
		if c.IsModuleMode() && c.moduleEnv != nil {
			if binding, imported := c.moduleEnv.ImportedNames[lit.Value]; imported && !binding.IsTypeOnly {
				if t, _, found := c.env.Resolve(lit.Value); found && t == types.Symbol {
					return types.Symbol
				}
			}
		}
		return nil
	case *parser.MemberExpression:
		// An enum member (`Choice.Yes`) is a unit type like a literal.
		if em, ok := lit.GetComputedType().(*types.EnumMemberType); ok {
			return em
		}
		return nil
	default:
		return nil // Not a literal we can narrow to
	}
}

func staticStringLiteralValue(expr parser.Expression) (string, bool) {
	switch lit := expr.(type) {
	case *parser.StringLiteral:
		return lit.Value, true
	case *parser.TemplateLiteral:
		var value string
		for _, part := range lit.Parts {
			stringPart, ok := part.(*parser.TemplateStringPart)
			if !ok {
				return "", false
			}
			value += stringPart.Value
		}
		return value, true
	default:
		return "", false
	}
}

// applyTypeNarrowing applies type narrowing to the current environment
// Returns a new environment with the narrowed types, or nil if no narrowing was applied
// For negated type guards, this applies inverted narrowing
func (c *Checker) applyTypeNarrowing(guard *TypeGuard) *Environment {
	if guard == nil {
		return nil
	}
	if guard.Also != nil {
		return c.applyGuardPair(guard, c.applyTypeNarrowing)
	}

	// If the guard is negated (e.g., x !== undefined), we need complement narrowing:
	// "x !== undefined" is true → x is NOT undefined → remove undefined from type.
	// Create a non-negated copy and use applyInvertedTypeNarrowing (complement logic).
	if guard.IsNegated {
		nonNegated := *guard
		nonNegated.IsNegated = false
		return c.applyInvertedTypeNarrowing(&nonNegated)
	}

	return c.applyPositiveTypeNarrowing(guard)
}

// applyTypeNarrowingWithFallback tries the old approach first, then falls back to compound narrowing
func (c *Checker) applyTypeNarrowingWithFallback(condition parser.Expression) *Environment {
	// First try the traditional single type guard approach
	guard := c.detectTypeGuard(condition)
	env := c.applyTypeNarrowing(guard)
	if env != nil {
		debugPrintf("// [TypeNarrowing] Used traditional approach\n")
		return env
	}

	// If that didn't work, try the compound approach
	debugPrintf("// [TypeNarrowing] Trying compound approach for condition: %T\n", condition)
	return c.applyTypeNarrowingFromCondition(condition)
}

// applyPositiveTypeNarrowing performs the actual positive type narrowing logic
func (c *Checker) applyPositiveTypeNarrowing(guard *TypeGuard) *Environment {
	// Check if this is a member expression narrowing (contains a dot)
	isMemberExpression := false
	for _, ch := range guard.VariableName {
		if ch == '.' {
			isMemberExpression = true
			break
		}
	}

	var originalType types.Type
	var isConst bool
	var found bool

	if isMemberExpression {
		// For member expressions like "this.value" or "obj.prop", we store the narrowing
		// in a separate map that will be consulted when checking member expressions

		var narrowedType types.Type

		// Check if this is a discriminant guard on a member expression
		if propMarker, ok := guard.NarrowedType.(*types.PropertyExistenceMarker); ok {
			originalType := c.resolveMemberExpressionOriginalType(guard.VariableName)
			if originalType == nil {
				debugPrintf("// [TypeNarrowing] Property-existence guard on member expression %s, but cannot resolve original type\n",
					guard.VariableName)
				return nil
			}
			var narrowed bool
			narrowedType, narrowed = c.filterUnionByProperty(originalType, propMarker.PropertyName, true)
			if !narrowed {
				debugPrintf("// [TypeNarrowing] Property-existence member narrowing failed for %s\n", guard.VariableName)
				return nil
			}
		} else if guard.DiscriminantProp != "" && guard.DiscriminantValue != nil {
			// For discriminant guards, we need to compute the narrowed type
			// First, get the original type of the member expression from the narrowings or by resolving
			originalType := c.memberRefType(guard.VariableName)
			if originalType == nil {
				debugPrintf("// [TypeNarrowing] Discriminant guard on member expression %s.%s, but cannot resolve original type\n",
					guard.VariableName, guard.DiscriminantProp)
				return nil
			}
			if c.narrowsAsMemberValue(guard, originalType) {
				return c.applyPositiveTypeNarrowing(memberValueGuard(guard))
			}

			// The original type must be a union for discriminated narrowing
			if unionType, ok := originalType.(*types.UnionType); ok {
				var matchingMembers []types.Type
				for _, memberType := range unionType.Types {
					if c.memberMatchesDiscriminant(memberType, guard.DiscriminantProp, guard.DiscriminantValue) {
						matchingMembers = append(matchingMembers, memberType)
						if checkerDebug {
							debugPrintf("// [TypeNarrowing] Member expr union member matches discriminant: %s\n", memberType.String())
						}
					}
				}

				if len(matchingMembers) > 0 {
					if len(matchingMembers) == 1 {
						narrowedType = matchingMembers[0]
					} else {
						narrowedType = types.NewUnionType(matchingMembers...)
					}
				}
			}

			if narrowedType == nil {
				debugPrintf("// [TypeNarrowing] Member expr discriminant narrowing failed for %s\n", guard.VariableName)
				return nil
			}
		} else {
			narrowedType = guard.NarrowedType
			if isTypeofFunctionMarker(narrowedType) {
				if t := c.typeofFunctionNarrowed(c.memberRefType(guard.VariableName)); t != nil {
					narrowedType = t
				}
			}
			if narrowedType == nil {
				debugPrintf("// [TypeNarrowing] Member expression narrowing has nil type for %s\n", guard.VariableName)
				return nil
			}
		}

		if checkerDebug {
			debugPrintf("// [TypeNarrowing] Member expression narrowing detected: %s -> %s\n", guard.VariableName, narrowedType.String())
		}

		// Create a new environment with the narrowing
		newEnv := NewEnclosedEnvironment(c.env)
		// Copy existing narrowings from the current environment
		for k, v := range c.env.narrowings {
			newEnv.narrowings[k] = v
		}
		// Also copy from outer environments if they have narrowings
		if c.env.outer != nil && c.env.outer.narrowings != nil {
			for k, v := range c.env.outer.narrowings {
				if _, exists := newEnv.narrowings[k]; !exists {
					newEnv.narrowings[k] = v
				}
			}
		}
		// Add the new narrowing
		newEnv.narrowings[guard.VariableName] = narrowedType
		debugPrintf("// [TypeNarrowing] Stored member narrowing in environment\n")
		return newEnv
	}

	// Regular identifier narrowing
	originalType, isConst, found = c.env.Resolve(guard.VariableName)
	if !found {
		debugPrintf("// [TypeNarrowing] Variable '%s' not found for narrowing\n", guard.VariableName)
		return nil
	}
	if t, live := c.overlayFor(guard.VariableName); live {
		// Narrowed by a straight-line assignment: the declared members the
		// assigned type can be (tsc's assignment-reduced type).
		originalType = t
		declared := c.declaredTypeOfRef(guard.VariableName)
		if reduced := c.assignmentReducedType(declared, t); reduced != nil {
			originalType = reduced
		} else if _, isUnion := declared.(*types.UnionType); declared != nil && !isUnion {
			originalType = declared
		}
	}
	originalType = c.inGuardAlternatives(guard, originalType)
	if originalType == nil {
		debugPrintf("// [TypeNarrowing] Variable '%s' found but has nil type\n", guard.VariableName)
		return nil
	}

	// Handle discriminated union narrowing (e.g., expr.kind === "num")
	if guard.DiscriminantProp != "" && guard.DiscriminantValue != nil {
		if checkerDebug {
			debugPrintf("// [TypeNarrowing] Discriminated union narrowing: %s.%s === %s\n",
				guard.VariableName, guard.DiscriminantProp, guard.DiscriminantValue.String())
		}

		// The original type must be a union for discriminated narrowing
		if unionType, ok := originalType.(*types.UnionType); ok {
			var matchingMembers []types.Type
			for _, memberType := range unionType.Types {
				// Check if this union member has the discriminant property with a matching value
				if c.memberMatchesDiscriminant(memberType, guard.DiscriminantProp, guard.DiscriminantValue) {
					matchingMembers = append(matchingMembers, memberType)
					if checkerDebug {
						debugPrintf("// [TypeNarrowing] Union member matches discriminant: %s\n", memberType.String())
					}
				}
			}

			if len(matchingMembers) > 0 {
				var narrowedType types.Type
				if len(matchingMembers) == 1 {
					narrowedType = matchingMembers[0]
				} else {
					narrowedType = types.NewUnionType(matchingMembers...)
				}

				if checkerDebug {
					debugPrintf("// [TypeNarrowing] Narrowed '%s' to discriminated type: %s\n",
						guard.VariableName, narrowedType.String())
				}

				narrowedEnv := NewEnclosedEnvironment(c.env)
				narrowedEnv.Define(guard.VariableName, narrowedType, isConst)
				return narrowedEnv
			}
		}

		debugPrintf("// [TypeNarrowing] Discriminated union narrowing failed for '%s'\n", guard.VariableName)
		if c.narrowsAsMemberValue(guard, originalType) {
			// Not a discriminated union: the property itself is narrowed.
			return c.applyPositiveTypeNarrowing(memberValueGuard(guard))
		}
		return nil
	}

	// Resolve forward references in the guard's narrowed type
	// This handles cases where type predicate functions were hoisted early (Pass 1a)
	// and the predicate type is still a GenericTypeAliasForwardReference
	if guard.NarrowedType != nil {
		guard.NarrowedType = c.resolveTypeAlias(guard.NarrowedType)
	}

	// Handle unknown types and union types
	var canNarrow bool
	var narrowedType types.Type

	if isTypeofFunctionMarker(guard.NarrowedType) {
		if t := c.typeofFunctionNarrowed(originalType); t != nil {
			narrowedEnv := NewEnclosedEnvironment(c.env)
			if narrowedEnv.Define(guard.VariableName, t, isConst) {
				return narrowedEnv
			}
		}
	}

	_, originalIsUnion := originalType.(*types.UnionType)
	if _, isPropMarker := guard.NarrowedType.(*types.PropertyExistenceMarker); isPropMarker && !originalIsUnion {
		// A PropertyExistenceMarker ("prop" in x, or a symbol-key `in`
		// check - see detectTypeGuard's Pattern 4) is a filter for UNION
		// members (consumed by the UnionType branch below via
		// typeHasProperty/filterUnionByProperty), not a real standalone
		// type - "x has property p" doesn't by itself refine what x IS
		// when x isn't already a union of candidates to narrow among.
		//
		// Falling through to the generic c.rel.IsAssignable(guard.
		// NarrowedType, originalType) branch below used to let this marker
		// get assigned as x's actual narrowed type whenever originalType
		// was Any or Unknown - IsAssignable trivially succeeds for
		// "anything is assignable to Any/from Unknown" - silently
		// replacing a plain `any`/`unknown` variable's real type with the
		// bare marker for the rest of the enclosing narrowed scope
		// (notably the remainder of a `&&` chain - see
		// applyTypeNarrowingFromCondition, which composes each operand's
		// narrowing into the next). A later index/member access on that
		// variable then type-checked against the marker's synthetic
		// "has-property-[[Symbol]]"/"has-property-<name>" pseudo-type
		// instead of its real one:
		//
		//   const arr: any = [1, 2]; const s = Symbol("x");
		//   true && s in arr && arr[s] === 1;
		//   // before: PS2001 "cannot apply index operator to type has-property-[[Symbol]]"
		//   // Node:   type-checks fine (arr stays `any` throughout)
		//
		// For a concrete non-union, non-Any/Unknown original type (e.g. an
		// interface), this was already effectively a no-op - IsAssignable
		// rejects the marker against anything but Any/Unknown - so this
		// branch doesn't change observable behavior there, only for the
		// two universal types where it was silently wrong. canNarrow stays
		// false, same as the "cannot narrow" fallback below.
		if checkerDebug {
			debugPrintf("// [TypeNarrowing] Property-existence guard on non-union '%s' (%s) - marker has nothing to filter, leaving type unchanged\n",
				guard.VariableName, originalType.String())
		}
		if withKey := c.inKeyRecordNarrowing(originalType, guard.NarrowedType.(*types.PropertyExistenceMarker).PropertyName); withKey != nil {
			canNarrow = true
			narrowedType = withKey
		}
	} else if _, isObjMarker := guard.NarrowedType.(*types.ObjectTypeMarker); isObjMarker && originalType == types.Any {
		// `typeof x === "object"` does not refine `any`.
	} else if _, isObjMarker := guard.NarrowedType.(*types.ObjectTypeMarker); isObjMarker && originalType == types.Unknown {
		// `typeof x === "object"` on `unknown` is `object | null`.
		canNarrow = true
		narrowedType = types.NewUnionType(types.NonPrimitive, types.Null)
	} else if obj, isObj := originalType.(*types.ObjectType); isObj && types.IsEmptyObjectType(obj) && isObjectMarker(guard.NarrowedType) {
		// `typeof x === "object"` on `{}` is `object`.
		canNarrow = true
		narrowedType = types.NonPrimitive
	} else if originalType == types.Unknown && guard.NarrowedType != nil {
		// Unknown can be narrowed to any specific type
		canNarrow = true
		narrowedType = guard.NarrowedType
	} else if _, isTypeParam := originalType.(*types.TypeParameterType); isTypeParam && guard.NarrowedType != nil && !isNarrowingMarker(guard.NarrowedType) && !c.rel.IsAssignable(guard.NarrowedType, originalType) {
		// A type parameter narrowed by a guard (`x instanceof C`,
		// `typeof x === "string"`) becomes the intersection `T & C`.
		canNarrow = true
		narrowedType = types.NewIntersectionType(originalType, guard.NarrowedType)
	} else if unionType, ok := originalType.(*types.UnionType); ok {
		// For union types, check if we can narrow based on type compatibility
		if guard.NarrowedType != nil {
			// Handle special marker types for compound type narrowing
			if _, ok := guard.NarrowedType.(*types.ObjectTypeMarker); ok {
				// typeof === "object" - keep only object-like types (objects, arrays, but not primitives)
				var objectMembers []types.Type
				for _, memberType := range unionType.Types {
					if obj, isObj := memberType.(*types.ObjectType); isObj && types.IsEmptyObjectType(obj) {
						// `{}` (an unknown narrowed by truthiness or a
						// null check) narrows to `object`.
						objectMembers = append(objectMembers, types.NonPrimitive)
					} else if c.passesObjectGuard(memberType, guard) {
						objectMembers = append(objectMembers, memberType)
					}
				}
				if len(objectMembers) > 0 {
					canNarrow = true
					if len(objectMembers) == 1 {
						narrowedType = objectMembers[0]
					} else {
						narrowedType = types.NewUnionType(objectMembers...)
					}
					if checkerDebug {
						debugPrintf("// [TypeNarrowing] Narrowed to object types: %s\n", narrowedType.String())
					}
				} else {
					debugPrintf("// [TypeNarrowing] No object types found in union\n")
					return nil
				}
			} else if propMarker, ok := guard.NarrowedType.(*types.PropertyExistenceMarker); ok {
				// "prop" in obj - keep only types that have the property
				var validMembers []types.Type
				for _, memberType := range distributeIntersectionMembers(unionType).Types {
					if c.typeHasProperty(memberType, propMarker.PropertyName) {
						validMembers = append(validMembers, memberType)
					}
				}
				if len(validMembers) > 0 {
					canNarrow = true
					if len(validMembers) == 1 {
						narrowedType = validMembers[0]
					} else {
						narrowedType = types.NewUnionType(validMembers...)
					}
					if checkerDebug {
						debugPrintf("// [TypeNarrowing] Narrowed to types with property '%s': %s\n", propMarker.PropertyName, narrowedType.String())
					}
				} else if withKey := c.inKeyRecordNarrowing(originalType, propMarker.PropertyName); withKey != nil {
					canNarrow = true
					narrowedType = withKey
				} else {
					debugPrintf("// [TypeNarrowing] No types with property '%s' found in union\n", propMarker.PropertyName)
					return nil
				}
				// For typeof "function" checks, find callable members in the union
			} else if objType, ok := guard.NarrowedType.(*types.ObjectType); ok && objType.IsCallable() {
				var callableMembers []types.Type
				debugPrintf("// [TypeNarrowing] Checking union members for callable types\n")
				for _, memberType := range unionType.Types {
					if checkerDebug {
						debugPrintf("// [TypeNarrowing] Checking member: %s (type: %T)\n", memberType.String(), memberType)
					}

					// Resolve type aliases to their underlying types
					resolvedType := c.resolveTypeAlias(memberType)
					if checkerDebug {
						debugPrintf("// [TypeNarrowing] Resolved member to: %s (type: %T)\n", resolvedType.String(), resolvedType)
					}

					if memberObj, ok := resolvedType.(*types.ObjectType); ok && memberObj.IsCallable() {
						callableMembers = append(callableMembers, memberType) // Keep original for narrowed type
						if checkerDebug {
							debugPrintf("// [TypeNarrowing] Found callable member: %s\n", memberType.String())
						}
					}
				}

				if len(callableMembers) > 0 {
					canNarrow = true
					if len(callableMembers) == 1 {
						narrowedType = callableMembers[0]
					} else {
						narrowedType = types.NewUnionType(callableMembers...)
					}
					if checkerDebug {
						debugPrintf("// [TypeNarrowing] Narrowed to callable types: %s\n", narrowedType.String())
					}
				} else {
					debugPrintf("// [TypeNarrowing] No callable members found in union\n")
					return nil
				}
			} else if _, isArray := guard.NarrowedType.(*types.ArrayType); isArray {
				// Array type predicate narrowing (e.g., Array.isArray) - keep only array members
				var arrayMembers []types.Type
				for _, memberType := range unionType.Types {
					if _, isArr := memberType.(*types.ArrayType); isArr {
						arrayMembers = append(arrayMembers, memberType)
					}
				}
				if len(arrayMembers) > 0 {
					canNarrow = true
					if len(arrayMembers) == 1 {
						narrowedType = arrayMembers[0]
					} else {
						narrowedType = types.NewUnionType(arrayMembers...)
					}
					if checkerDebug {
						debugPrintf("// [TypeNarrowing] Narrowed to array types: %s\n", narrowedType.String())
					}
				} else {
					// No array in the union — narrow to the predicate type directly
					canNarrow = true
					narrowedType = guard.NarrowedType
				}
			} else if derived := c.instanceofDerivedMembers(unionType, guard); derived != nil {
				canNarrow = true
				narrowedType = derived
			} else if unionType.ContainsType(guard.NarrowedType) {
				// Regular type narrowing - union contains the exact target type
				canNarrow = true
				narrowedType = guard.NarrowedType
			} else if c.rel.IsAssignable(guard.NarrowedType, originalType) {
				// Type predicate narrowing - the predicate type is assignable to the original
				// This handles cases like narrowing DriverNode|ChildMap to ValueNode<unknown>
				canNarrow = true
				narrowedType = guard.NarrowedType
			} else if c.unionContainsTypeParam(unionType) {
				// tsc's getNarrowedType, member by member: a member related to
				// the guard type is kept (T extends C stays T), the guard type
				// replaces a member it is a subtype of; with neither, the guard
				// type itself.
				canNarrow = true
				var kept []types.Type
				for _, m := range unionType.Types {
					if guard.Instanceof {
						if c.isDerivedFrom(m, guard.NarrowedType) {
							kept = append(kept, m)
						}
						continue
					}
					if c.rel.IsAssignable(m, guard.NarrowedType) {
						kept = append(kept, m)
					} else if c.rel.IsAssignable(guard.NarrowedType, m) {
						kept = append(kept, guard.NarrowedType)
					}
				}
				switch len(kept) {
				case 0:
					narrowedType = guard.NarrowedType
				case 1:
					narrowedType = kept[0]
				default:
					narrowedType = types.NewUnionType(kept...)
				}
				if checkerDebug {
					debugPrintf("// [TypeNarrowing] Generic union narrowed to predicate type: %s\n", narrowedType.String())
				}
			} else {
				// For instanceof narrowing, filter union members that are compatible with the narrowed type
				var compatibleMembers []types.Type
				for _, memberType := range unionType.Types {
					// Check if this member is compatible with the narrowed type
					if c.isTypeCompatibleForInstanceof(memberType, guard.NarrowedType) {
						compatibleMembers = append(compatibleMembers, memberType)
					}
				}

				if len(compatibleMembers) > 0 {
					canNarrow = true
					if len(compatibleMembers) == 1 {
						narrowedType = compatibleMembers[0]
					} else {
						narrowedType = types.NewUnionType(compatibleMembers...)
					}
					if checkerDebug {
						debugPrintf("// [TypeNarrowing] Narrowed to compatible types: %s\n", narrowedType.String())
					}
				} else {
					if checkerDebug {
						debugPrintf("// [TypeNarrowing] Union '%s' does not contain type '%s' - skipping narrowing\n",
							originalType.String(), guard.NarrowedType.String())
					}
					return nil
				}
			}
		}
	} else if guard.NarrowedType != nil && c.rel.IsAssignable(guard.NarrowedType, originalType) {
		// Allow narrowing if the narrowed type is assignable to the original type
		// This handles cases like narrowing 'string' to '"foo"' (literal type)
		canNarrow = true
		narrowedType = guard.NarrowedType
		if checkerDebug {
			debugPrintf("// [TypeNarrowing] Narrowing '%s' from '%s' to more specific type '%s'\n",
				guard.VariableName, originalType.String(), guard.NarrowedType.String())
		}
	} else if _, isObj := originalType.(*types.ObjectType); isObj && guard.Instanceof && guard.NarrowedType != nil &&
		!isNarrowingMarker(guard.NarrowedType) && !c.isDerivedFrom(originalType, guard.NarrowedType) {
		// An A that is an instance of an unrelated class B is an A & B.
		canNarrow = true
		narrowedType = types.NewIntersectionType(originalType, guard.NarrowedType)
	} else if _, isObj := originalType.(*types.ObjectType); isObj && guard.Predicate && guard.NarrowedType != nil &&
		!isNarrowingMarker(guard.NarrowedType) && !c.rel.IsAssignable(originalType, guard.NarrowedType) {
		// A type predicate for a type unrelated to the declared one narrows
		// to their intersection (tsc's getNarrowedType): an A that passes
		// isB is an A & B.
		canNarrow = true
		narrowedType = types.NewIntersectionType(originalType, guard.NarrowedType)
	} else if isTypeofPrimitive(guard.NarrowedType) && isTypeofPrimitive(c.rel.GetWidenedType(originalType)) {
		// `typeof x === "string"` with x a number (declared, or narrowed by
		// its initializer): nothing is left.
		canNarrow = true
		narrowedType = types.Never
	} else {
		// NarrowedType might be nil for discriminated union guards that couldn't find a match
		narrowedTypeStr := "<nil>"
		if guard.NarrowedType != nil {
			narrowedTypeStr = guard.NarrowedType.String()
		}
		if checkerDebug {
			debugPrintf("// [TypeNarrowing] Variable '%s' has type '%s', cannot narrow to '%s'\n",
				guard.VariableName, originalType.String(), narrowedTypeStr)
		}
		return nil
	}

	if !canNarrow {
		return nil
	}

	// Create a new environment that inherits from the current one
	narrowedEnv := NewEnclosedEnvironment(c.env)

	// Define the variable with the narrowed type in the new environment
	// We redefine rather than update to shadow the outer scope
	success := narrowedEnv.Define(guard.VariableName, narrowedType, isConst)
	if !success {
		debugPrintf("// [TypeNarrowing] Failed to define narrowed type for '%s'\n", guard.VariableName)
		return nil
	}

	if checkerDebug {
		debugPrintf("// [TypeNarrowing] Narrowed variable '%s' from '%s' to '%s'\n",
			guard.VariableName, originalType.String(), narrowedType.String())
	}

	return narrowedEnv
}

// applyInvertedTypeNarrowing creates an environment for the else branch with inverted type constraints
// For "if (typeof x === 'string')", the else branch knows x is NOT a string
// For negated guards (e.g., !== check), this applies positive narrowing instead
func (c *Checker) applyInvertedTypeNarrowing(guard *TypeGuard) *Environment {
	if guard == nil {
		return nil
	}
	if guard.Also != nil {
		return c.applyGuardPair(guard, c.applyInvertedTypeNarrowing)
	}

	// If the guard is negated (e.g., x !== undefined), the else branch means
	// "x !== undefined" is false → x IS undefined → narrow TO undefined.
	// Create a non-negated copy and use applyPositiveTypeNarrowing.
	if guard.IsNegated {
		nonNegated := *guard
		nonNegated.IsNegated = false
		return c.applyPositiveTypeNarrowing(&nonNegated)
	}

	// Check if this is a member expression narrowing
	isMemberExpression := false
	for _, ch := range guard.VariableName {
		if ch == '.' {
			isMemberExpression = true
			break
		}
	}

	if isMemberExpression {
		// For member expressions, we need to apply complement narrowing
		// We need to get the original type to compute the complement
		// For typeof checks on union types, the complement is "union minus the narrowed type"

		// Check if this is a discriminant guard on a member expression
		if guard.DiscriminantProp != "" && guard.DiscriminantValue != nil {
			// For discriminant guards on member expressions, we need to compute the complement
			originalType := c.memberRefType(guard.VariableName)
			if originalType == nil {
				debugPrintf("// [InvertedTypeNarrowing] Discriminant guard on member expression %s.%s, but cannot resolve original type\n",
					guard.VariableName, guard.DiscriminantProp)
				return nil
			}
			if c.narrowsAsMemberValue(guard, originalType) {
				return c.applyInvertedTypeNarrowing(memberValueGuard(guard))
			}

			if unionType, ok := originalType.(*types.UnionType); ok {
				var nonMatchingMembers []types.Type
				for _, memberType := range unionType.Types {
					if !c.memberMatchesDiscriminant(memberType, guard.DiscriminantProp, guard.DiscriminantValue) {
						nonMatchingMembers = append(nonMatchingMembers, memberType)
						if checkerDebug {
							debugPrintf("// [InvertedTypeNarrowing] Member expr union member does not match: %s\n", memberType.String())
						}
					}
				}

				if len(nonMatchingMembers) > 0 {
					var narrowedType types.Type
					if len(nonMatchingMembers) == 1 {
						narrowedType = nonMatchingMembers[0]
					} else {
						narrowedType = types.NewUnionType(nonMatchingMembers...)
					}

					newEnv := NewEnclosedEnvironment(c.env)
					for k, v := range c.env.narrowings {
						newEnv.narrowings[k] = v
					}
					if c.env.outer != nil && c.env.outer.narrowings != nil {
						for k, v := range c.env.outer.narrowings {
							if _, exists := newEnv.narrowings[k]; !exists {
								newEnv.narrowings[k] = v
							}
						}
					}
					newEnv.narrowings[guard.VariableName] = narrowedType
					if checkerDebug {
						debugPrintf("// [InvertedTypeNarrowing] Member expr discriminant else narrowing: %s -> %s\n",
							guard.VariableName, narrowedType.String())
					}
					return newEnv
				}
			}

			debugPrintf("// [InvertedTypeNarrowing] Member expr discriminant else narrowing failed for %s\n", guard.VariableName)
			return nil
		}

		// Non-discriminant member expression complement narrowing
		if guard.NarrowedType == nil {
			debugPrintf("// [InvertedTypeNarrowing] Member expression complement narrowing has nil type for %s\n", guard.VariableName)
			return nil
		}
		if propMarker, ok := guard.NarrowedType.(*types.PropertyExistenceMarker); ok {
			originalType := c.resolveMemberExpressionOriginalType(guard.VariableName)
			if originalType == nil {
				debugPrintf("// [InvertedTypeNarrowing] Property-existence guard on member expression %s, but cannot resolve original type\n",
					guard.VariableName)
				return nil
			}
			if narrowedType, narrowed := c.filterUnionByProperty(originalType, propMarker.PropertyName, false); narrowed {
				newEnv := NewEnclosedEnvironment(c.env)
				for k, v := range c.env.narrowings {
					newEnv.narrowings[k] = v
				}
				if c.env.outer != nil && c.env.outer.narrowings != nil {
					for k, v := range c.env.outer.narrowings {
						if _, exists := newEnv.narrowings[k]; !exists {
							newEnv.narrowings[k] = v
						}
					}
				}
				newEnv.narrowings[guard.VariableName] = narrowedType
				if checkerDebug {
					debugPrintf("// [InvertedTypeNarrowing] Member expr property-existence else narrowing: %s -> %s\n",
						guard.VariableName, narrowedType.String())
				}
				return newEnv
			}
			debugPrintf("// [InvertedTypeNarrowing] Member expr property-existence else narrowing failed for %s\n", guard.VariableName)
			return nil
		}

		debugPrintf("// [InvertedTypeNarrowing] Member expression complement narrowing: %s\n", guard.VariableName)

		// Create a special marker indicating this is a complement narrowing
		// The actual narrowing will be applied when checking the member expression
		// For now, we store the guard with IsNegated=true to indicate complement
		newEnv := NewEnclosedEnvironment(c.env)
		// Copy existing narrowings
		for k, v := range c.env.narrowings {
			newEnv.narrowings[k] = v
		}
		// Also copy from outer environments
		if c.env.outer != nil && c.env.outer.narrowings != nil {
			for k, v := range c.env.outer.narrowings {
				if _, exists := newEnv.narrowings[k]; !exists {
					newEnv.narrowings[k] = v
				}
			}
		}
		// Store a complement narrowing marker (we'll handle this specially in checkMemberExpression)
		// For typeof checks, we can create a complement marker
		// This is a simplified approach: just mark it as "not the narrowed type"
		if guard.NarrowedType != nil {
			newEnv.narrowings[guard.VariableName+"__complement"] = guard.NarrowedType
			debugPrintf("// [InvertedTypeNarrowing] Stored complement marker for %s\n", guard.VariableName)
			// A narrowing of the reference copied from the enclosing scope
			// (a branch arm that assigns it seeds its declared type) would
			// be read before the marker: narrow it here instead.
			if cur, ok := newEnv.narrowings[guard.VariableName]; ok {
				if u, isUnion := cur.(*types.UnionType); isUnion {
					remaining := types.Type(u)
					removed := []types.Type{guard.NarrowedType}
					if gu, ok := guard.NarrowedType.(*types.UnionType); ok {
						removed = gu.Types
					}
					for _, r := range removed {
						if ru, ok := remaining.(*types.UnionType); ok {
							remaining = ru.RemoveType(r)
						}
					}
					newEnv.narrowings[guard.VariableName] = remaining
				}
			}
		}

		// Back-propagate narrowing to the base object for optional chaining guards
		// e.g., opts?.prop !== undefined means opts itself is not undefined
		if guard.OptionalChainingBaseExpr != nil {
			c.narrowBaseObjectFromOptionalChaining(guard.OptionalChainingBaseExpr, newEnv)
		}

		return newEnv
	}

	// Check if the variable exists in the current environment
	originalType, isConst, found := c.env.Resolve(guard.VariableName)
	if !found {
		debugPrintf("// [InvertedTypeNarrowing] Variable '%s' not found\n", guard.VariableName)
		return nil
	}
	if t, live := c.overlayFor(guard.VariableName); live {
		// Narrowed by a straight-line assignment: the declared members the
		// assigned type can be (tsc's assignment-reduced type).
		originalType = t
		declared := c.declaredTypeOfRef(guard.VariableName)
		if reduced := c.assignmentReducedType(declared, t); reduced != nil {
			originalType = reduced
		} else if _, isUnion := declared.(*types.UnionType); declared != nil && !isUnion {
			originalType = declared
		}
	}
	originalType = c.inGuardAlternatives(guard, originalType)

	// Handle discriminated union narrowing in else branch
	// e.g., after "if (expr.kind === 'num')", the else branch has all members except those with kind='num'
	if guard.DiscriminantProp != "" && guard.DiscriminantValue != nil {
		if checkerDebug {
			debugPrintf("// [InvertedTypeNarrowing] Discriminated union else branch: %s.%s !== %s\n",
				guard.VariableName, guard.DiscriminantProp, guard.DiscriminantValue.String())
		}

		if unionType, ok := originalType.(*types.UnionType); ok {
			var nonMatchingMembers []types.Type
			for _, memberType := range unionType.Types {
				if !c.memberMatchesDiscriminant(memberType, guard.DiscriminantProp, guard.DiscriminantValue) {
					nonMatchingMembers = append(nonMatchingMembers, memberType)
					if checkerDebug {
						debugPrintf("// [InvertedTypeNarrowing] Union member does not match: %s\n", memberType.String())
					}
				}
			}

			if len(nonMatchingMembers) > 0 {
				var narrowedType types.Type
				if len(nonMatchingMembers) == 1 {
					narrowedType = nonMatchingMembers[0]
				} else {
					narrowedType = types.NewUnionType(nonMatchingMembers...)
				}

				if checkerDebug {
					debugPrintf("// [InvertedTypeNarrowing] Narrowed '%s' to non-matching types: %s\n",
						guard.VariableName, narrowedType.String())
				}

				narrowedEnv := NewEnclosedEnvironment(c.env)
				narrowedEnv.Define(guard.VariableName, narrowedType, isConst)
				return narrowedEnv
			}
		}
		// A single object whose discriminant is exactly that unit value is
		// ruled out: after `x.kind !== A && x.kind !== B` nothing is left.
		if objType, ok := c.resolveObjectTypeForNarrowing(originalType); ok && !isUnionTypeValue(originalType) {
			if propType, exists := objType.Props()[guard.DiscriminantProp]; exists && isUnitType(propType) && c.rel.IsIdenticalType(propType, guard.DiscriminantValue) {
				narrowedEnv := NewEnclosedEnvironment(c.env)
				if narrowedEnv.Define(guard.VariableName, types.Never, isConst) {
					return narrowedEnv
				}
			}
		}

		debugPrintf("// [InvertedTypeNarrowing] Discriminated union else branch failed for '%s'\n", guard.VariableName)
		if c.narrowsAsMemberValue(guard, originalType) {
			// Not a discriminated union: the property itself is narrowed.
			return c.applyInvertedTypeNarrowing(memberValueGuard(guard))
		}
		return nil
	}

	// Handle union types: remove the narrowed type from the union
	if unionType, ok := originalType.(*types.UnionType); ok {
		// For array type predicate inverted narrowing (e.g., !Array.isArray(x)), remove array members
		if guard.NarrowedType != nil {
			if _, isArray := guard.NarrowedType.(*types.ArrayType); isArray {
				var nonArrayMembers []types.Type
				for _, memberType := range unionType.Types {
					if _, isArr := memberType.(*types.ArrayType); !isArr {
						nonArrayMembers = append(nonArrayMembers, memberType)
					}
				}
				if len(nonArrayMembers) < len(unionType.Types) && len(nonArrayMembers) > 0 {
					var narrowedType types.Type
					if len(nonArrayMembers) == 1 {
						narrowedType = nonArrayMembers[0]
					} else {
						narrowedType = types.NewUnionType(nonArrayMembers...)
					}
					narrowedEnv := NewEnclosedEnvironment(c.env)
					narrowedEnv.Define(guard.VariableName, narrowedType, isConst)
					if checkerDebug {
						debugPrintf("// [InvertedTypeNarrowing] Array.isArray false: '%s' narrowed to non-array: %s\n",
							guard.VariableName, narrowedType.String())
					}
					return narrowedEnv
				}
			}
			if _, isObjectMarker := guard.NarrowedType.(*types.ObjectTypeMarker); isObjectMarker {
				var nonObjectMembers []types.Type
				for _, memberType := range unionType.Types {
					if !c.passesObjectGuard(memberType, guard) {
						nonObjectMembers = append(nonObjectMembers, memberType)
					}
				}
				if len(nonObjectMembers) < len(unionType.Types) {
					var narrowedType types.Type = types.Never
					if len(nonObjectMembers) == 1 {
						narrowedType = nonObjectMembers[0]
					} else if len(nonObjectMembers) > 1 {
						narrowedType = types.NewUnionType(nonObjectMembers...)
					}
					narrowedEnv := NewEnclosedEnvironment(c.env)
					narrowedEnv.Define(guard.VariableName, narrowedType, isConst)
					if checkerDebug {
						debugPrintf("// [InvertedTypeNarrowing] object-like false: '%s' narrowed to non-object: %s\n",
							guard.VariableName, narrowedType.String())
					}
					return narrowedEnv
				}
			}
			if propMarker, ok := guard.NarrowedType.(*types.PropertyExistenceMarker); ok {
				if narrowedType, narrowed := c.filterUnionByProperty(unionType, propMarker.PropertyName, false); narrowed {
					narrowedEnv := NewEnclosedEnvironment(c.env)
					narrowedEnv.Define(guard.VariableName, narrowedType, isConst)
					if checkerDebug {
						debugPrintf("// [InvertedTypeNarrowing] property-existence false: '%s' narrowed to property absence: %s\n",
							guard.VariableName, narrowedType.String())
					}
					return narrowedEnv
				}
			}
		}
		// The else branch of instanceof drops the members derived from the
		// class.
		if (guard.Instanceof || guard.Predicate) && guard.NarrowedType != nil {
			var rest []types.Type
			for _, m := range unionType.Types {
				if guard.Instanceof && !c.isDerivedFrom(m, guard.NarrowedType) ||
					guard.Predicate && !c.isAssignableWithExpansion(m, guard.NarrowedType) {
					rest = append(rest, m)
				}
			}
			if len(rest) > 0 && len(rest) < len(unionType.Types) {
				narrowedType := rest[0]
				if len(rest) > 1 {
					narrowedType = types.NewUnionType(rest...)
				}
				narrowedEnv := NewEnclosedEnvironment(c.env)
				narrowedEnv.Define(guard.VariableName, narrowedType, isConst)
				return narrowedEnv
			}
		}
		// For typeof "function" inverted narrowing, filter out callable members
		if guard.NarrowedType != nil {
			if guardObj, ok := guard.NarrowedType.(*types.ObjectType); ok && guardObj.IsCallable() {
				var nonCallableMembers []types.Type
				for _, memberType := range unionType.Types {
					resolvedMember := c.resolveTypeAlias(memberType)
					isCallable := false
					if memberObj, ok := resolvedMember.(*types.ObjectType); ok && memberObj.IsCallable() {
						isCallable = true
					}
					if !isCallable {
						nonCallableMembers = append(nonCallableMembers, memberType)
					}
				}
				if len(nonCallableMembers) < len(unionType.Types) && len(nonCallableMembers) > 0 {
					var narrowedType types.Type
					if len(nonCallableMembers) == 1 {
						narrowedType = nonCallableMembers[0]
					} else {
						narrowedType = types.NewUnionType(nonCallableMembers...)
					}
					narrowedEnv := NewEnclosedEnvironment(c.env)
					narrowedEnv.Define(guard.VariableName, narrowedType, isConst)
					if checkerDebug {
						debugPrintf("// [InvertedTypeNarrowing] typeof function: '%s' narrowed to non-callable: %s\n",
							guard.VariableName, narrowedType.String())
					}
					return narrowedEnv
				}
			}
		}

		// The else branch of `typeof x === "string"` drops every member
		// whose values all have that typeof: the primitive, its literals,
		// and a type parameter constrained to them.
		if guard.NarrowedType != nil && !guard.Predicate && !guard.Instanceof && isTypeofPrimitive(guard.NarrowedType) {
			var rest []types.Type
			for _, m := range unionType.Types {
				base := m
				if tp, isTP := m.(*types.TypeParameterType); isTP && tp.Parameter != nil && tp.Parameter.Constraint != nil {
					base = tp.Parameter.Constraint
				}
				if !c.allOfTypeof(base, guard.NarrowedType) {
					rest = append(rest, m)
				}
			}
			if len(rest) < len(unionType.Types) {
				var narrowedType types.Type = types.Never
				if len(rest) == 1 {
					narrowedType = rest[0]
				} else if len(rest) > 1 {
					narrowedType = types.NewUnionType(rest...)
				}
				narrowedEnv := NewEnclosedEnvironment(c.env)
				narrowedEnv.Define(guard.VariableName, narrowedType, isConst)
				return narrowedEnv
			}
		}

		// When the guard's narrowed type is itself a union (e.g., null | undefined from == null),
		// remove each member individually
		canRemove := false
		if guard.NarrowedType != nil {
			if guardUnion, ok := guard.NarrowedType.(*types.UnionType); ok {
				// Check if ANY member of the guard union is in the original union
				for _, guardMember := range guardUnion.Types {
					if unionType.ContainsType(guardMember) {
						canRemove = true
						break
					}
				}
			} else {
				canRemove = unionType.ContainsType(guard.NarrowedType)
			}
		}
		if canRemove {
			remainingType := types.Type(unionType)
			if guardUnion, ok := guard.NarrowedType.(*types.UnionType); ok {
				for _, guardMember := range guardUnion.Types {
					if ut, ok := remainingType.(*types.UnionType); ok {
						remainingType = ut.RemoveType(guardMember)
					}
				}
			} else {
				remainingType = unionType.RemoveType(guard.NarrowedType)
			}

			// Create environment with the remaining type(s)
			narrowedEnv := NewEnclosedEnvironment(c.env)
			success := narrowedEnv.Define(guard.VariableName, remainingType, isConst)
			if !success {
				debugPrintf("// [InvertedTypeNarrowing] Failed to define inverted narrowed type for '%s'\n", guard.VariableName)
				return nil
			}

			if checkerDebug {
				debugPrintf("// [InvertedTypeNarrowing] Variable '%s' narrowed from '%s' to '%s' in else branch\n",
					guard.VariableName, originalType.String(), remainingType.String())
			}
			return narrowedEnv
		} else {
			narrowedTypeStr := "<nil>"
			if guard.NarrowedType != nil {
				narrowedTypeStr = guard.NarrowedType.String()
			}
			if checkerDebug {
				debugPrintf("// [InvertedTypeNarrowing] Union '%s' does not contain type '%s' - no inverted narrowing\n",
					originalType.String(), narrowedTypeStr)
			}
			return nil
		}
	}

	// A primitive whose typeof the guard matches leaves nothing in the else
	// branch: `typeof x === "number"` on number.
	if base := c.rel.GetWidenedType(originalType); guard.NarrowedType != nil && !guard.Predicate && !guard.Instanceof && isTypeofPrimitive(base) && base == guard.NarrowedType {
		narrowedEnv := NewEnclosedEnvironment(c.env)
		if narrowedEnv.Define(guard.VariableName, types.Never, isConst) {
			return narrowedEnv
		}
	}

	// So does `typeof x === "object"` on `object`.
	if originalType == types.NonPrimitive && isObjectMarker(guard.NarrowedType) {
		narrowedEnv := NewEnclosedEnvironment(c.env)
		if narrowedEnv.Define(guard.VariableName, types.Never, isConst) {
			return narrowedEnv
		}
	}

	// A unit type compared unequal to itself leaves nothing: after
	// `k !== "a" && k !== "b"` over "a" | "b" the second step sees k: "b".
	if guard.NarrowedType != nil && isUnitType(originalType) && c.rel.IsIdenticalType(originalType, guard.NarrowedType) {
		narrowedEnv := NewEnclosedEnvironment(c.env)
		if narrowedEnv.Define(guard.VariableName, types.Never, isConst) {
			return narrowedEnv
		}
	}

	// For literal narrowing on non-union types, the else branch doesn't provide useful narrowing
	// (if x is string and we check x === "foo", in the else branch x is still string, just not "foo")
	// But for typeof narrowing on unknown, the else branch is still useful
	if originalType == types.Unknown {
		// unknown narrows as `{} | null | undefined` (tsc's
		// unknownUnionType): `x !== null` leaves `{} | undefined`.
		if rest := c.unknownWithoutNullish(guard.NarrowedType); rest != nil {
			narrowedEnv := NewEnclosedEnvironment(c.env)
			if narrowedEnv.Define(guard.VariableName, rest, isConst) {
				return narrowedEnv
			}
		}
		narrowedTypeStr := "<nil>"
		if guard.NarrowedType != nil {
			narrowedTypeStr = guard.NarrowedType.String()
		}
		debugPrintf("// [InvertedTypeNarrowing] Variable '%s' remains unknown in else branch (but not %s)\n",
			guard.VariableName, narrowedTypeStr)
		return nil // No environment change needed for unknown
	}

	originalTypeStr := "<nil>"
	if originalType != nil {
		originalTypeStr = originalType.String()
	}
	debugPrintf("// [InvertedTypeNarrowing] No inverted narrowing applied for type '%s'\n", originalTypeStr)
	return nil
}

// checkImpossibleComparison detects when two types have no overlap and comparison is impossible
// For example: comparing literal "foo" with literal "bar", or string with number
func (c *Checker) checkImpossibleComparison(leftType, rightType types.Type, operator string, node parser.Node) {
	// Only check strict equality and inequality operators
	if operator != "===" && operator != "!==" && operator != "==" && operator != "!=" {
		return
	}

	// A type predicate's call is a boolean value.
	if _, ok := leftType.(*types.TypePredicateType); ok {
		leftType = types.Boolean
	}
	if _, ok := rightType.(*types.TypePredicateType); ok {
		rightType = types.Boolean
	}

	// Skip if either type is Any - anything can be compared to Any
	if leftType == types.Any || rightType == types.Any || leftType == types.Unknown || rightType == types.Unknown {
		return
	}
	// null and undefined compare with anything (isTypeEqualityComparableTo).
	if leftType == types.Null || leftType == types.Undefined || rightType == types.Null || rightType == types.Undefined {
		return
	}

	// Check if the types have any overlap
	if !c.typesHaveOverlap(genericKeysConstrained(leftType), genericKeysConstrained(rightType)) {
		// reportOperatorError shows the literals' base types when those do
		// not overlap either (getBaseTypesIfUnrelated).
		if lb, rb := c.baseTypeOfLiteralForReport(leftType), c.baseTypeOfLiteralForReport(rightType); !c.typesHaveOverlap(lb, rb) {
			leftType, rightType = lb, rb
		}
		c.addErrorAtStart(node, errors.TS2367, fmt.Sprintf("This comparison appears to be unintentional because the types '%s' and '%s' have no overlap.", leftType.String(), rightType.String()))
	}
}

// genericKeysConstrained replaces keyof T of a generic T (also as an
// intersection member: keyof T & string) by its constraint string | number |
// symbol, which is what tsc's comparable relation relates it through.
func genericKeysConstrained(t types.Type) types.Type {
	switch tt := t.(type) {
	case *types.KeyofType:
		switch tt.OperandType.(type) {
		case *types.TypeParameterType, *types.IndexedAccessType, *types.ConditionalType:
			return types.NewUnionType(types.String, types.Number, types.Symbol)
		}
	case *types.IntersectionType:
		changed := false
		members := make([]types.Type, len(tt.Types))
		for i, m := range tt.Types {
			members[i] = genericKeysConstrained(m)
			changed = changed || members[i] != m
		}
		if changed {
			return types.NewIntersectionType(members...)
		}
	}
	return t
}

// typesHaveOverlap checks if two types have any possible overlap
func (c *Checker) typesHaveOverlap(type1, type2 types.Type) bool {
	// Same types always overlap
	if type1.Equals(type2) {
		return true
	}

	// Any and Unknown overlap with everything
	if type1 == types.Any || type2 == types.Any || type1 == types.Unknown || type2 == types.Unknown {
		return true
	}

	// Special case for typeof checks: always allow checking against string literals "string", "number", etc.
	// This is a common pattern in TypeScript: typeof x === "string"
	if lit1, isLit1 := type1.(*types.LiteralType); isLit1 && lit1.Value.IsString() {
		strValue := lit1.Value.ToString()
		if strValue == "string" || strValue == "number" || strValue == "boolean" ||
			strValue == "undefined" || strValue == "function" || strValue == "object" {
			return true // Allow typeof pattern
		}
	}

	if lit2, isLit2 := type2.(*types.LiteralType); isLit2 && lit2.Value.IsString() {
		strValue := lit2.Value.ToString()
		if strValue == "string" || strValue == "number" || strValue == "boolean" ||
			strValue == "undefined" || strValue == "function" || strValue == "object" {
			return true // Allow typeof pattern
		}
	}

	// Handle union types - check if any member of one union overlaps with the other type
	if union1, ok := type1.(*types.UnionType); ok {
		for _, memberType := range union1.Types {
			if c.typesHaveOverlap(memberType, type2) {
				return true
			}
		}
		return false
	}

	if union2, ok := type2.(*types.UnionType); ok {
		for _, memberType := range union2.Types {
			if c.typesHaveOverlap(type1, memberType) {
				return true
			}
		}
		return false
	}

	// Handle enum member types - they overlap with their underlying values
	if enumMember1, ok := type1.(*types.EnumMemberType); ok {
		// Check if enum member's value overlaps with type2
		if enumMember1.Value != nil {
			switch val := enumMember1.Value.(type) {
			case int:
				// Numeric enum member overlaps with number literals and number type
				if lit2, isLit2 := type2.(*types.LiteralType); isLit2 && lit2.Value.IsNumber() {
					if lit2.Value.IsIntegerNumber() {
						return int(lit2.Value.AsInteger()) == val
					} else {
						return int(lit2.Value.AsFloat()) == val
					}
				}
				return type2 == types.Number
			case string:
				// String enum member overlaps with string literals and string type
				if lit2, isLit2 := type2.(*types.LiteralType); isLit2 && lit2.Value.IsString() {
					return lit2.Value.ToString() == val
				}
				return type2 == types.String
			}
		}
	}

	if enumMember2, ok := type2.(*types.EnumMemberType); ok {
		// Check if enum member's value overlaps with type1
		if enumMember2.Value != nil {
			switch val := enumMember2.Value.(type) {
			case int:
				// Numeric enum member overlaps with number literals and number type
				if lit1, isLit1 := type1.(*types.LiteralType); isLit1 && lit1.Value.IsNumber() {
					if lit1.Value.IsIntegerNumber() {
						return int(lit1.Value.AsInteger()) == val
					} else {
						return int(lit1.Value.AsFloat()) == val
					}
				}
				return type1 == types.Number
			case string:
				// String enum member overlaps with string literals and string type
				if lit1, isLit1 := type1.(*types.LiteralType); isLit1 && lit1.Value.IsString() {
					return lit1.Value.ToString() == val
				}
				return type1 == types.String
			}
		}
	}

	// Handle literal types
	isLiteral1 := types.IsLiteral(type1)
	isLiteral2 := types.IsLiteral(type2)

	if isLiteral1 && isLiteral2 {
		// Both are literal types - they overlap only if they have the same value
		return type1.Equals(type2)
	}

	if isLiteral1 {
		// Check if literal type1 is assignable to type2
		return c.rel.IsAssignable(type1, type2)
	}

	if isLiteral2 {
		// Check if literal type2 is assignable to type1
		return c.rel.IsAssignable(type2, type1)
	}

	// Handle basic types - for strict equality, different primitive types don't overlap
	// Exception: allow comparisons with null/undefined as these are common runtime checks
	if type1 == types.Null || type1 == types.Undefined || type2 == types.Null || type2 == types.Undefined {
		return true // Allow comparisons with null/undefined
	}

	// Special case: Allow string comparison with object for typeof checks (common pattern)
	_, isObject1 := type1.(*types.ObjectType)
	_, isObject2 := type2.(*types.ObjectType)
	if (isObject1 && type2 == types.String) || (isObject2 && type1 == types.String) {
		return true // Allow object to be compared with string (for typeof checks)
	}

	// Special case: Allow number comparison with object for typeof checks (common pattern)
	if (isObject1 && type2 == types.Number) || (isObject2 && type1 == types.Number) {
		return true // Allow object to be compared with number (for typeof checks)
	}

	// Special case: Allow boolean comparison with object for typeof checks (common pattern)
	if (isObject1 && type2 == types.Boolean) || (isObject2 && type1 == types.Boolean) {
		return true // Allow object to be compared with boolean (for typeof checks)
	}

	widenedType1 := c.rel.GetWidenedType(type1)
	widenedType2 := c.rel.GetWidenedType(type2)
	if widenedType1 == widenedType2 {
		return true
	}
	// tsc's isTypeEqualityComparableTo, in either direction.
	return c.rel.IsComparable(type1, type2) || c.rel.IsComparable(type2, type1)
}

// isLiteralAssignableToType checks if a literal type is assignable to another type
func (c *Checker) isLiteralAssignableToType(literal *types.LiteralType, targetType types.Type) bool {
	// A string literal is assignable to string type
	if literal.Value.IsString() && targetType == types.String {
		return true
	}
	// A number literal is assignable to number type
	if literal.Value.IsNumber() && targetType == types.Number {
		return true
	}
	// A boolean literal is assignable to boolean type
	if literal.Value.IsBoolean() && targetType == types.Boolean {
		return true
	}
	return false
}

// areLiteralValuesEqual checks if two literal values are equal
func (c *Checker) areLiteralValuesEqual(val1, val2 vm.Value) bool {
	// Use the vm.Value's built-in comparison methods
	return val1.StrictlyEquals(val2)
}

// resolveTypeAlias recursively resolves type aliases to their underlying types
func (c *Checker) resolveTypeAlias(t types.Type) types.Type {
	// Use the existing GetEffectiveType function which handles AliasType resolution
	effective := types.GetEffectiveType(t)
	if effective != t {
		if checkerDebug {
			debugPrintf("// [TypeNarrowing] Resolved alias %s -> %s\n", t.String(), effective.String())
		}
		return effective
	}

	// Handle different type structures
	switch typ := t.(type) {
	case *types.InstantiatedType:
		// For instantiated generic types, try to substitute and resolve
		if checkerDebug {
			debugPrintf("// [TypeNarrowing] Resolving InstantiatedType: %s\n", typ.String())
		}
		substituted := typ.Substitute()
		if checkerDebug {
			debugPrintf("// [TypeNarrowing] InstantiatedType substituted to: %s\n", substituted.String())
		}
		return c.resolveTypeAlias(substituted) // Recursively resolve the result
	case *types.GenericTypeAliasForwardReference:
		// Try to resolve forward references by looking up the alias name
		debugPrintf("// [TypeNarrowing] Attempting to resolve GenericTypeAliasForwardReference: %s\n", typ.AliasName)
		// First try type namespace (interfaces, type aliases), then value namespace
		resolvedType, found := c.env.ResolveType(typ.AliasName)
		if typ.Scope != nil {
			// Where the reference was written wins (an import from a module
			// in a cycle names its declaration there).
			if t, ok := typ.Scope(typ.AliasName); ok {
				resolvedType, found = t, true
			}
		}
		if found && resolvedType == t {
			return t
		}
		if found {
			if checkerDebug {
				debugPrintf("// [TypeNarrowing] Found type '%s' in type environment: %s (type: %T)\n", typ.AliasName, resolvedType.String(), resolvedType)
			}
			if genericType, ok := resolvedType.(*types.GenericType); ok && len(typ.TypeArguments) > 0 {
				if checkerDebug {
					debugPrintf("// [TypeNarrowing] Instantiating generic type with %d args\n", len(typ.TypeArguments))
				}
				instantiated := types.NewInstantiatedType(genericType, typ.TypeArguments)
				return c.resolveTypeAlias(instantiated.Substitute())
			}
			return c.resolveTypeAlias(resolvedType)
		} else if resolvedType, _, found := c.env.Resolve(typ.AliasName); found {
			if checkerDebug {
				debugPrintf("// [TypeNarrowing] Found type alias '%s' in value environment: %s (type: %T)\n", typ.AliasName, resolvedType.String(), resolvedType)
			}
			if genericType, ok := resolvedType.(*types.GenericType); ok && len(typ.TypeArguments) > 0 {
				if checkerDebug {
					debugPrintf("// [TypeNarrowing] Instantiating generic type with %d args\n", len(typ.TypeArguments))
				}
				instantiated := types.NewInstantiatedType(genericType, typ.TypeArguments)
				return c.resolveTypeAlias(instantiated.Substitute())
			}
			return c.resolveTypeAlias(resolvedType)
		} else {
			debugPrintf("// [TypeNarrowing] Could not resolve GenericTypeAliasForwardReference: %s\n", typ.AliasName)
		}
	default:
		// Not a resolvable type, return as-is
		return t
	}

	return t
}

// applyTypeNarrowingFromCondition recursively walks logical expressions and composes narrowed environments
// This handles compound conditions like "a && b && c" by applying each constraint in sequence
func (c *Checker) applyTypeNarrowingFromCondition(condition parser.Expression) *Environment {
	// `!!x` is true exactly when x is truthy: it narrows as x does
	// (`!!this.ws && this.ws.readyState`).
	if outer, ok := condition.(*parser.PrefixExpression); ok && outer.Operator == "!" {
		if inner, ok := outer.Right.(*parser.PrefixExpression); ok && inner.Operator == "!" {
			return c.applyTypeNarrowingFromCondition(inner.Right)
		}
	}
	// Handle logical AND expressions by composing environments
	if infixExpr, ok := condition.(*parser.InfixExpression); ok && infixExpr.Operator == "&&" {
		// For "a && b", first apply narrowing from "a", then apply "b" in that narrowed context

		// Apply narrowing from left side
		leftEnv := c.applyTypeNarrowingFromCondition(infixExpr.Left)
		if leftEnv == nil {
			// If left side doesn't narrow, try just the right side
			return c.applyTypeNarrowingFromCondition(infixExpr.Right)
		}

		// Save current environment and switch to the narrowed one
		originalEnv := c.env
		c.env = leftEnv

		// Apply narrowing from right side in the already-narrowed environment
		rightEnv := c.applyTypeNarrowingFromCondition(infixExpr.Right)

		// Restore original environment
		c.env = originalEnv

		// Return the composed environment (rightEnv already includes leftEnv constraints)
		if rightEnv != nil {
			return rightEnv
		}
		return leftEnv
	}

	// Handle logical OR expressions: if (x === "a" || x === "b" || x === "c")
	// Each operand narrows x to a literal; the union gives x: "a" | "b" | "c"
	if infixExpr, ok := condition.(*parser.InfixExpression); ok && infixExpr.Operator == "||" {
		// Collect all equality guards from the || chain
		guards := c.collectOrEqualityGuards(condition)
		if len(guards) > 0 {
			// All guards must be on the same variable and be positive (===)
			varName := guards[0].VariableName
			allSameVar := true
			var literalTypes []types.Type
			for _, g := range guards {
				if g.VariableName != varName || g.IsNegated {
					allSameVar = false
					break
				}
				if g.NarrowedType != nil {
					literalTypes = append(literalTypes, g.NarrowedType)
				}
			}
			if allSameVar && len(literalTypes) == len(guards) {
				// Narrow to the union of all literal types
				var narrowedType types.Type
				if len(literalTypes) == 1 {
					narrowedType = literalTypes[0]
				} else {
					narrowedType = types.NewUnionType(literalTypes...)
				}
				originalType, isConst, found := c.env.Resolve(varName)
				if found && originalType != nil {
					narrowedEnv := NewEnclosedEnvironment(c.env)
					narrowedEnv.Define(varName, narrowedType, isConst)
					if checkerDebug {
						debugPrintf("// [TypeNarrowing] OR-chain equality narrowing: '%s' -> %s\n", varName, narrowedType.String())
					}
					return narrowedEnv
				}
			}
		}
		return c.applyOrUnionNarrowing(infixExpr)
	}

	// Handle truthiness checks (bare identifiers)
	if ident, ok := condition.(*parser.Identifier); ok {
		// This is a truthiness check like "if (x)" - eliminates null and undefined
		return c.applyTruthinessNarrowing(ident.Value)
	}

	// Handle truthiness checks on member expressions like "if (this.next)"
	if memberExpr, ok := condition.(*parser.MemberExpression); ok {
		return c.applyMemberTruthinessNarrowing(memberExpr)
	}

	// A truthy optional chain `a.b?.c` also proves its receivers non-nullish.
	if chain, ok := condition.(*parser.OptionalChainingExpression); ok {
		return c.narrowNonNullish(chain)
	}

	// `!x.done` keeps the union members of x whose `done` may be falsy.
	if prefix, ok := condition.(*parser.PrefixExpression); ok && prefix.Operator == "!" {
		if memberExpr, ok := prefix.Right.(*parser.MemberExpression); ok {
			if env := c.applyMemberFalsinessNarrowing(memberExpr); env != nil {
				return env
			}
		}
	}

	// Handle single type guard expressions
	guard := c.detectTypeGuard(condition)
	return c.applyTypeNarrowing(guard)
}

// applyOrUnionNarrowing narrows `A || B` generally: a binding narrowed by
// both A and B is the union of its two narrowed types (e.g. a discriminated
// union's `s.kind === "c" || s.kind === "s"` leaves s as the two members).
// A binding only one side narrows keeps its type. nil if nothing narrows.
func (c *Checker) applyOrUnionNarrowing(expr *parser.InfixExpression) *Environment {
	base := c.env
	leftEnv := c.applyTypeNarrowingFromCondition(expr.Left)
	if leftEnv == nil {
		return nil
	}
	rightEnv := c.applyTypeNarrowingFromCondition(expr.Right)
	if rightEnv == nil {
		return nil
	}
	left := narrowedBindings(leftEnv, base)
	right := narrowedBindings(rightEnv, base)
	var result *Environment
	for name, lt := range left {
		rt, ok := right[name]
		if !ok {
			continue
		}
		_, isConst, found := base.Resolve(name)
		if !found {
			continue
		}
		if result == nil {
			result = NewEnclosedEnvironment(base)
		}
		result.Define(name, types.NewUnionType(lt, rt), isConst)
	}
	return result
}

// narrowedBindings returns the bindings env defines on top of base (the
// innermost definition of each), i.e. what a narrowing changed.
func narrowedBindings(env, base *Environment) map[string]types.Type {
	out := make(map[string]types.Type)
	e := env
	for ; e != nil && e != base; e = e.outer {
		for name, info := range e.symbols {
			if _, seen := out[name]; !seen {
				out[name] = info.Type
			}
		}
	}
	if e == nil {
		return nil // not layered on base: nothing to attribute to the narrowing
	}
	return out
}

// collectOrEqualityGuards recursively walks an || chain and collects type guards
// from each leaf condition. Returns nil if any leaf is not a simple equality guard.
func (c *Checker) collectOrEqualityGuards(condition parser.Expression) []*TypeGuard {
	if infixExpr, ok := condition.(*parser.InfixExpression); ok && infixExpr.Operator == "||" {
		left := c.collectOrEqualityGuards(infixExpr.Left)
		right := c.collectOrEqualityGuards(infixExpr.Right)
		if left == nil || right == nil {
			return nil
		}
		return append(left, right...)
	}
	guard := c.detectTypeGuard(condition)
	if guard == nil {
		return nil
	}
	return []*TypeGuard{guard}
}

// applyInvertedOrNarrowing handles control flow narrowing for compound || conditions.
// For "if (A || B) { throw }", after the throw both !A and !B must hold.
// This recursively processes || chains and applies inverted narrowing for each term.
func (c *Checker) applyInvertedOrNarrowing(condition parser.Expression) {
	infixExpr, ok := condition.(*parser.InfixExpression)
	if !ok || infixExpr.Operator != "||" {
		// Base case: single condition — detect guard and apply inverted narrowing
		guard := c.detectTypeGuard(condition)
		if guard != nil {
			invertedEnv := c.applyInvertedTypeNarrowing(guard)
			if invertedEnv != nil {
				debugPrintf("// [Checker IfStmt] OR-compound: applying inverted narrowing for guard on '%s'\n", guard.VariableName)
				c.env = invertedEnv
			}
		} else {
			// Try inverted truthiness narrowing for the base case
			// e.g., for "!c.items" in "if (!c.items || ...) { return }"
			// after the if, c.items is truthy (not null/undefined)
			invertedEnv := c.applyInvertedTruthinessNarrowing(condition)
			if invertedEnv != nil {
				c.env = invertedEnv
			}
		}
		return
	}

	// Recursive case: A || B — apply inverted narrowing for both sides
	c.applyInvertedOrNarrowing(infixExpr.Left)
	c.applyInvertedOrNarrowing(infixExpr.Right)
}

// applyInvertedTruthinessNarrowing handles control flow narrowing for truthiness conditions
// that guard a terminating block. For example:
//
//	if (!x) { return } => after return, x is truthy (non-null/undefined)
//	if (x) { return }  => after return, x is falsy (null/undefined) - less useful
//
// Returns a narrowed environment or nil if no narrowing was applied.
func (c *Checker) applyInvertedTruthinessNarrowing(condition parser.Expression) *Environment {
	// Handle !x pattern: if (!x) { return } => x is truthy after
	if prefixExpr, ok := condition.(*parser.PrefixExpression); ok && prefixExpr.Operator == "!" {
		if ident, ok := prefixExpr.Right.(*parser.Identifier); ok {
			return c.applyTruthinessNarrowing(ident.Value)
		}
		if memberExpr, ok := prefixExpr.Right.(*parser.MemberExpression); ok {
			return c.applyMemberTruthinessNarrowing(memberExpr)
		}
		if chain, ok := prefixExpr.Right.(*parser.OptionalChainingExpression); ok {
			// if (!a?.b) { return } => a and a.b are non-nullish after
			return c.narrowNonNullish(chain)
		}
	}
	// if (res.done) { return } => res is a union member whose done may be
	// falsy after.
	if memberExpr, ok := condition.(*parser.MemberExpression); ok {
		return c.applyMemberFalsinessNarrowing(memberExpr)
	}
	// Handle bare x pattern: if (x) { return } => x is falsy after (null/undefined)
	// This is less common and less useful, skip for now
	return nil
}

// memberDiscriminantElse narrows the else branch of `if (x.done)` and
// `if (!x.done)` by the discriminant's falsiness or truthiness.
func (c *Checker) memberDiscriminantElse(condition parser.Expression) *Environment {
	if memberExpr, ok := condition.(*parser.MemberExpression); ok {
		return c.applyMemberFalsinessNarrowing(memberExpr)
	}
	if prefix, ok := condition.(*parser.PrefixExpression); ok && prefix.Operator == "!" {
		if memberExpr, ok := prefix.Right.(*parser.MemberExpression); ok {
			return c.applyMemberTruthinessNarrowing(memberExpr)
		}
	}
	return nil
}

// applyTruthinessNarrowing handles bare identifier checks like "if (x)"
// This eliminates null and undefined from union types
func (c *Checker) applyTruthinessNarrowing(varName string) *Environment {
	originalType, isConst, found := c.env.Resolve(varName)
	if !found {
		return nil
	}
	if originalType == types.Unknown && c.strictNullChecks {
		// A truthy unknown is `{}` (tsc narrows unknown as {} | null | undefined).
		narrowedEnv := NewEnclosedEnvironment(c.env)
		if narrowedEnv.Define(varName, types.NewObjectType(), isConst) {
			return narrowedEnv
		}
	}

	// If it's a union type, remove null and undefined
	if unionType, ok := originalType.(*types.UnionType); ok {
		var truthyMembers []types.Type
		changed := false
		for _, member := range unionType.Types {
			// Definitely falsy members (null, undefined, void, false, "", 0) go.
			m := types.RemoveFalsyTypes(member)
			changed = changed || m != member
			if m != types.Never {
				truthyMembers = append(truthyMembers, m)
			}
		}

		if changed {
			// We actually narrowed something
			var narrowedType types.Type
			if len(truthyMembers) == 0 {
				return nil // Would be never, but that's likely an error
			} else if len(truthyMembers) == 1 {
				narrowedType = truthyMembers[0]
			} else {
				narrowedType = types.NewUnionType(truthyMembers...)
			}

			// Create narrowed environment
			narrowedEnv := NewEnclosedEnvironment(c.env)
			if narrowedEnv.Define(varName, narrowedType, isConst) {
				if checkerDebug {
					debugPrintf("// [TypeNarrowing] Truthiness check narrowed '%s' from '%s' to '%s'\n",
						varName, originalType.String(), narrowedType.String())
				}
				return narrowedEnv
			}
		}
	}

	return nil
}

// narrowBaseObjectFromOptionalChaining narrows the base object of an optional chaining expression.
// When opts?.prop !== undefined, opts itself must not be undefined (otherwise opts?.prop would be undefined).
// This removes null and undefined from the base object's type in the given environment.
func (c *Checker) narrowBaseObjectFromOptionalChaining(baseExpr parser.Expression, env *Environment) {
	if baseExpr == nil {
		return
	}

	// Helper to remove null/undefined from a type, returning the narrowed type or nil if no change
	removeNullUndefined := func(t types.Type) types.Type {
		unionType, ok := t.(*types.UnionType)
		if !ok {
			return nil
		}
		var nonNullMembers []types.Type
		for _, member := range unionType.Types {
			if member != types.Null && member != types.Undefined {
				nonNullMembers = append(nonNullMembers, member)
			}
		}
		if len(nonNullMembers) >= len(unionType.Types) || len(nonNullMembers) == 0 {
			return nil // nothing to narrow
		}
		if len(nonNullMembers) == 1 {
			return nonNullMembers[0]
		}
		return types.NewUnionType(nonNullMembers...)
	}

	// Case 1: base is an identifier (e.g., opts in opts?.prop)
	if ident, ok := baseExpr.(*parser.Identifier); ok {
		originalType, isConst, found := c.env.Resolve(ident.Value)
		if !found || originalType == nil {
			return
		}
		if narrowedType := removeNullUndefined(originalType); narrowedType != nil {
			env.Define(ident.Value, narrowedType, isConst)
			if checkerDebug {
				debugPrintf("// [TypeNarrowing] Back-propagated optional chaining narrowing: '%s' from '%s' to '%s'\n",
					ident.Value, originalType.String(), narrowedType.String())
			}
		}
		return
	}

	// Case 2: base is a member expression (e.g., req.options in req.options?.effort)
	// Store the narrowed type in env.narrowings using the member key
	if memberExpr, ok := baseExpr.(*parser.MemberExpression); ok {
		memberKey := expressionToNarrowingKey(memberExpr)
		if memberKey == "" {
			return
		}
		// Visit the member expression to get its current type
		c.visit(memberExpr)
		memberType := memberExpr.GetComputedType()
		if memberType == nil {
			return
		}
		if narrowedType := removeNullUndefined(memberType); narrowedType != nil {
			env.narrowings[memberKey] = narrowedType
			if checkerDebug {
				debugPrintf("// [TypeNarrowing] Back-propagated optional chaining narrowing for member: '%s' from '%s' to '%s'\n",
					memberKey, memberType.String(), narrowedType.String())
			}
		}
	}
}

// applyMemberTruthinessNarrowing handles truthiness checks on member expressions like "if (this.next)"
// This eliminates null and undefined from the member expression's type
func (c *Checker) applyMemberTruthinessNarrowing(memberExpr *parser.MemberExpression) *Environment {
	if propIdent, ok := memberExpr.Property.(*parser.Identifier); ok {
		baseKey := expressionToNarrowingKey(memberExpr.Object)
		if baseKey != "" {
			if originalType, isConst, found := c.env.Resolve(baseKey); found && originalType != nil {
				if unionType, ok := originalType.(*types.UnionType); ok {
					var matchingMembers []types.Type
					for _, memberType := range unionType.Types {
						objType, ok := c.resolveObjectTypeForNarrowing(memberType)
						if !ok {
							continue
						}
						propType, exists := objType.Props()[propIdent.Value]
						if !exists {
							continue
						}
						if propLit, ok := propType.(*types.LiteralType); ok && propLit.Value.IsTruthy() {
							matchingMembers = append(matchingMembers, memberType)
						}
					}

					if len(matchingMembers) > 0 && len(matchingMembers) < len(unionType.Types) {
						var narrowedType types.Type
						if len(matchingMembers) == 1 {
							narrowedType = matchingMembers[0]
						} else {
							narrowedType = types.NewUnionType(matchingMembers...)
						}

						newEnv := NewEnclosedEnvironment(c.env)
						if newEnv.Define(baseKey, narrowedType, isConst) {
							if checkerDebug {
								debugPrintf("// [TypeNarrowing] Member truthiness discriminant narrowed '%s' from '%s' to '%s'\n",
									baseKey, originalType.String(), narrowedType.String())
							}
							return newEnv
						}
					}
				}
			}
		}
	}

	memberKey := expressionToNarrowingKey(memberExpr)
	if memberKey == "" {
		return nil
	}

	// Visit the member expression to get its current type
	c.visit(memberExpr)
	memberType := memberExpr.GetComputedType()
	if memberType == nil {
		return nil
	}

	// If it's a union type, remove null and undefined
	unionType, ok := memberType.(*types.UnionType)
	if !ok {
		return nil
	}

	var truthyMembers []types.Type
	changed := false
	for _, member := range unionType.Types {
		m := types.RemoveFalsyTypes(member)
		changed = changed || m != member
		if m != types.Never {
			truthyMembers = append(truthyMembers, m)
		}
	}

	if !changed {
		return nil // Nothing was narrowed
	}

	var narrowedType types.Type
	if len(truthyMembers) == 0 {
		return nil
	} else if len(truthyMembers) == 1 {
		narrowedType = truthyMembers[0]
	} else {
		narrowedType = types.NewUnionType(truthyMembers...)
	}

	// Create narrowed environment with member narrowing
	newEnv := NewEnclosedEnvironment(c.env)
	for k, v := range c.env.narrowings {
		newEnv.narrowings[k] = v
	}
	if c.env.outer != nil && c.env.outer.narrowings != nil {
		for k, v := range c.env.outer.narrowings {
			if _, exists := newEnv.narrowings[k]; !exists {
				newEnv.narrowings[k] = v
			}
		}
	}
	newEnv.narrowings[memberKey] = narrowedType
	if checkerDebug {
		debugPrintf("// [TypeNarrowing] Member truthiness check narrowed '%s' from '%s' to '%s'\n",
			memberKey, memberType.String(), narrowedType.String())
	}
	return newEnv
}

// applyMemberFalsinessNarrowing narrows the union-typed base of `x.prop` to
// the members whose prop is not a truthy literal, for `if (!x.done)`. It
// returns nil when that removes no member.
func (c *Checker) applyMemberFalsinessNarrowing(memberExpr *parser.MemberExpression) *Environment {
	propIdent, ok := memberExpr.Property.(*parser.Identifier)
	if !ok {
		return nil
	}
	baseKey := expressionToNarrowingKey(memberExpr.Object)
	if baseKey == "" {
		return nil
	}
	originalType, isConst, found := c.env.Resolve(baseKey)
	if !found {
		return nil
	}
	unionType, ok := originalType.(*types.UnionType)
	if !ok {
		return nil
	}
	var kept []types.Type
	for _, memberType := range unionType.Types {
		if objType, ok := c.resolveObjectTypeForNarrowing(memberType); ok {
			if lit, ok := objType.Props()[propIdent.Value].(*types.LiteralType); ok && lit.Value.IsTruthy() {
				continue
			}
		}
		kept = append(kept, memberType)
	}
	if len(kept) == 0 || len(kept) == len(unionType.Types) {
		return nil
	}
	newEnv := NewEnclosedEnvironment(c.env)
	if !newEnv.Define(baseKey, types.NewUnionType(kept...), isConst) {
		return nil
	}
	return newEnv
}

// isObjectLikeType checks if a type represents an object-like value (objects, arrays, functions)
// This is used for "typeof x === 'object'" narrowing
func (c *Checker) isObjectLikeType(t types.Type) bool {
	switch t.(type) {
	case *types.ObjectType, *types.ArrayType, *types.MappedType, *types.TupleType:
		return true
	default:
		// Primitives like string, number, boolean are not object-like
		return false
	}
}

// unionContainsTypeParam checks if a union type contains any TypeParameterType member
func (c *Checker) unionContainsTypeParam(unionType *types.UnionType) bool {
	for _, member := range unionType.Types {
		if _, ok := member.(*types.TypeParameterType); ok {
			return true
		}
	}
	return false
}

// isTypeCompatibleForInstanceof checks if a type could be an instance of the target type
// This is used for instanceof narrowing with union types
func (c *Checker) isTypeCompatibleForInstanceof(memberType, targetType types.Type) bool {
	// If they're exactly the same, they're compatible
	if memberType.Equals(targetType) {
		return true
	}
	// tsc filters by the subtype relation, where an indexed access its
	// constraint makes any (TRoot['ctx']) is no subtype of the guard type.
	if c.isAnyConstrainedAccess(memberType) {
		return false
	}

	// Check if memberType is assignable to targetType or vice versa
	if c.rel.IsAssignable(memberType, targetType) || c.rel.IsAssignable(targetType, memberType) {
		return true
	}

	// Primitives like number, string are not compatible with Date instances
	switch memberType {
	case types.Number, types.String, types.Boolean, types.Null, types.Undefined:
		return false
	}

	// Function types (with call signatures) are not compatible with Date instances
	if memberObj, ok := memberType.(*types.ObjectType); ok {
		if targetObj, ok := targetType.(*types.ObjectType); ok {
			// If memberType has call signatures but targetType doesn't, they're incompatible
			// This prevents ContextFn<T> from being considered compatible with Date instances
			if len(memberObj.CallSigs()) > 0 && len(targetObj.CallSigs()) == 0 {
				return false
			}
			// If both are object types without call signatures, they might be compatible
			if len(memberObj.CallSigs()) == 0 && len(targetObj.CallSigs()) == 0 {
				return true
			}
		}
	}

	return false
}

// memberMatchesDiscriminant checks if a union member has a discriminant property
// with a value that matches the expected literal type.
// Used for discriminated union narrowing like: if (expr.kind === "num")
func (c *Checker) memberMatchesDiscriminant(memberType types.Type, propName string, expectedValue types.Type) bool {
	propType, optional, exists := c.discriminantProperty(memberType, propName)
	if !exists {
		return false
	}
	if expectedValue == falsyDiscriminant {
		return types.ExtractFalsyTypes(propType) != types.Never
	}
	if expectedValue == types.Undefined && optional {
		return true
	}

	// Check if the property type matches the expected value
	// For literal types, we need to compare the literal values using StrictlyEquals
	if expectedLit, ok := expectedValue.(*types.LiteralType); ok {
		if propLit, ok := propType.(*types.LiteralType); ok {
			// Compare literal values using VM's StrictlyEquals
			return propLit.Value.StrictlyEquals(expectedLit.Value)
		}
	}

	// For general type comparison
	return c.rel.IsAssignable(expectedValue, propType)
}

// discriminantProperty reads propName off a union member, which may be an
// intersection. An intersection's property is optional only when every part
// declaring it marks it optional.
func (c *Checker) discriminantProperty(memberType types.Type, propName string) (types.Type, bool, bool) {
	if inter, ok := memberType.(*types.IntersectionType); ok {
		apparent, ok := c.apparentType(inter).(*types.IntersectionType)
		if !ok {
			return nil, false, false
		}
		propType := c.getPropertyTypeFromIntersection(apparent, propName)
		if propType == nil || propType == types.Never {
			return nil, false, false
		}
		optional := true
		for _, part := range apparent.Types {
			if obj, ok := c.resolveObjectTypeForNarrowing(part); ok {
				if _, has := obj.Props()[propName]; has && !obj.IsPropertyOptional(propName) {
					optional = false
				}
			}
		}
		return propType, optional, true
	}
	objType, ok := c.resolveObjectTypeForNarrowing(memberType)
	if !ok {
		return nil, false, false
	}
	propType, exists := objType.Props()[propName]
	if !exists {
		return nil, false, false
	}
	return propType, objType.IsPropertyOptional(propName), true
}

func (c *Checker) resolveObjectTypeForNarrowing(t types.Type) (*types.ObjectType, bool) {
	switch typ := t.(type) {
	case *types.ObjectType:
		return typ, true
	case *types.InstantiatedType:
		if obj, ok := typ.Substitute().(*types.ObjectType); ok {
			return obj, true
		}
	case *types.TypeAliasForwardReference:
		if resolved, found := c.env.ResolveType(typ.AliasName); found {
			if obj, ok := resolved.(*types.ObjectType); ok {
				return obj, true
			}
		}
	}
	return nil, false
}

func (c *Checker) filterUnionByProperty(t types.Type, propertyName string, wantPresent bool) (types.Type, bool) {
	unionType, ok := t.(*types.UnionType)
	if !ok {
		// A lone `{ id } & (A | B)` (or an alias instance of one) filters
		// its alternatives like a union.
		if spread := distributeIntersectionMembers(&types.UnionType{Types: []types.Type{t}}); len(spread.Types) > 1 {
			unionType = spread
		} else {
			if c.typeHasProperty(t, propertyName) == wantPresent {
				return t, true
			}
			return nil, false
		}
	}

	unionType = distributeIntersectionMembers(unionType)
	var matchingMembers []types.Type
	for _, memberType := range unionType.Types {
		if c.typeHasProperty(memberType, propertyName) == wantPresent {
			matchingMembers = append(matchingMembers, memberType)
		}
	}

	if len(matchingMembers) == 0 || len(matchingMembers) == len(unionType.Types) {
		return nil, false
	}
	if len(matchingMembers) == 1 {
		return matchingMembers[0], true
	}
	return types.NewUnionType(matchingMembers...), true
}

// inGuardAlternatives lets an `in` guard on a lone `{ id } & (A | B)` (or
// an alias instance of one) filter its alternatives like a union's. A
// forward-referenced alias instance is instantiated first.
// FIXME: inside an import cycle (tRPC's transformer.ts and rpc/envelopes.ts)
// the alias is not defined yet when this runs, so nothing is filtered.
func (c *Checker) inGuardAlternatives(guard *TypeGuard, t types.Type) types.Type {
	if _, isIn := guard.NarrowedType.(*types.PropertyExistenceMarker); !isIn || t == nil {
		return t
	}
	expand := func(m types.Type) types.Type {
		if ref, ok := m.(*types.GenericTypeAliasForwardReference); ok {
			if inst := c.instantiateAliasReference(ref); inst != nil {
				return inst
			}
		}
		return m
	}
	if u, isUnion := t.(*types.UnionType); isUnion {
		members := make([]types.Type, len(u.Types))
		changed := false
		for i, m := range u.Types {
			members[i] = expand(m)
			changed = changed || members[i] != m
		}
		if changed {
			return types.NewUnionType(members...)
		}
		return t
	}
	t = expand(t)
	if spread := distributeIntersectionMembers(&types.UnionType{Types: []types.Type{t}}); len(spread.Types) > 1 {
		return spread
	}
	return t
}

// maxDistributedMembers bounds distributeIntersectionMembers' product.
const maxDistributedMembers = 64

// distributeIntersectionMembers rewrites the members `X & (A | B)` of u as
// `X & A` and `X & B`, as tsc normalizes intersections of unions, so `in`
// narrowing can filter each alternative on its own.
func distributeIntersectionMembers(u *types.UnionType) *types.UnionType {
	var out []types.Type
	changed := false
	members := u.Types
	// A generic alias instance (TRPCResponse<TData, TError>) stands for
	// its union or intersection.
	for i, m := range members {
		if inst, ok := m.(*types.InstantiatedType); ok {
			switch sub := inst.Substitute().(type) {
			case *types.UnionType:
				if !changed {
					members = append([]types.Type(nil), members[:i]...)
				}
				members = append(members, sub.Types...)
				changed = true
				continue
			case *types.IntersectionType:
				if !changed {
					members = append([]types.Type(nil), members[:i]...)
				}
				members = append(members, sub)
				changed = true
				continue
			}
		}
		if changed {
			members = append(members, m)
		}
	}
	for _, m := range members {
		inter, ok := m.(*types.IntersectionType)
		if !ok {
			out = append(out, m)
			continue
		}
		products := [][]types.Type{nil}
		for _, part := range inter.Types {
			alts := []types.Type{part}
			if pu, isUnion := part.(*types.UnionType); isUnion {
				alts = pu.Types
				changed = true
			}
			var next [][]types.Type
			for _, p := range products {
				for _, a := range alts {
					next = append(next, append(append([]types.Type(nil), p...), a))
				}
			}
			products = next
		}
		if len(out)+len(products) > maxDistributedMembers {
			return u
		}
		for _, p := range products {
			out = append(out, types.NewIntersectionType(p...))
		}
	}
	if !changed {
		return u
	}
	if nu, ok := types.NewUnionType(out...).(*types.UnionType); ok {
		return nu
	}
	return u
}

// typeHasProperty checks if a type has a specific property
// This is used for "prop in obj" narrowing
func (c *Checker) typeHasProperty(t types.Type, propertyName string) bool {
	switch typ := t.(type) {
	case *types.ObjectType:
		// Check if the object type has this property
		_, exists := typ.Props()[propertyName]
		return exists
	case *types.IntersectionType:
		// `{ id } & ErrorResponse` has what any of its parts has.
		for _, part := range typ.Types {
			if c.typeHasProperty(part, propertyName) {
				return true
			}
		}
		return false
	case *types.InstantiatedType:
		return c.typeHasProperty(typ.Substitute(), propertyName)
	case *types.MappedType:
		// Partial<{ a: 1 }> left unexpanded in a union.
		if expanded := c.expandIfMappedType(typ); expanded != t {
			return c.typeHasProperty(expanded, propertyName)
		}
		return false
	case *types.ArrayType:
		// Arrays have "length" property and some built-in methods
		if propertyName == "length" {
			return true
		}
		// For other properties, check if it's a known array method
		// We can use the existing prototype system for this
		if methodType := c.env.GetPrimitivePrototypeMethodType("array", propertyName); methodType != nil {
			return true
		}
		return false
	default:
		// For primitives, check their prototype methods
		var primitiveKey string
		switch t {
		case types.String:
			primitiveKey = "string"
		case types.Number:
			primitiveKey = "number"
		case types.Boolean:
			primitiveKey = "boolean"
		case types.Symbol:
			primitiveKey = "symbol"
		default:
			return false
		}

		if methodType := c.env.GetPrimitivePrototypeMethodType(primitiveKey, propertyName); methodType != nil {
			return true
		}
		return false
	}
}

// mergePostIfTypes merges variable types from the then-branch and else-branch after
// a non-terminating if-statement without an else clause. This handles patterns like:
//
//	if (x === null) { x = "default"; }
//	return x;  // x should be string, not string | null
//
// The merged type is the union of the then-branch final type and the else-branch type.
// When both branches narrow to the same type, the union simplifies (e.g., string | string = string).
func (c *Checker) mergePostIfTypes(originalEnv *Environment, narrowedEnv *Environment, typeGuard *TypeGuard) {
	if narrowedEnv == nil || typeGuard == nil {
		return
	}

	varName := typeGuard.VariableName
	isMemberExpr := false
	for _, ch := range varName {
		if ch == '.' {
			isMemberExpr = true
			break
		}
	}

	if !isMemberExpr {
		// --- Identifier-based narrowing merge ---
		// Get the then-branch final type from the narrowed env (may have been updated by assignments)
		thenInfo, exists := narrowedEnv.symbols[varName]
		if !exists {
			return
		}
		thenType := thenInfo.Type

		// Get the else-branch type via inverted narrowing
		var elseType types.Type
		invertedEnv := c.applyInvertedTypeNarrowing(typeGuard)
		if invertedEnv != nil {
			if elseInfo, exists := invertedEnv.symbols[varName]; exists {
				elseType = elseInfo.Type
			}
		}
		if elseType == nil {
			// Fall back to original type
			origType, _, found := originalEnv.Resolve(varName)
			if found {
				elseType = origType
			}
		}
		if elseType == nil {
			return
		}

		// Compute merged type
		mergedType := c.computeMergedType(thenType, elseType)

		// Only create narrowing if merged type differs from original
		origType, _, _ := originalEnv.Resolve(varName)
		if origType != nil && !c.typesEqual(mergedType, origType) {
			mergedEnv := NewEnclosedEnvironment(originalEnv)
			mergedEnv.Define(varName, mergedType, false)
			c.env = mergedEnv
			if checkerDebug {
				debugPrintf("// [MergePostIf] Merged '%s': then=%s, else=%s → %s\n",
					varName, thenType.String(), elseType.String(), mergedType.String())
			}
		}
	} else {
		// --- Member expression narrowing merge ---
		// Check if the narrowed env's member expression was updated by assignment
		thenType, exists := narrowedEnv.narrowings[varName]
		if !exists {
			return
		}

		// If the type wasn't modified (still equals what the condition narrowed to),
		// no merge needed — the then-branch didn't reassign
		if c.typesEqual(thenType, typeGuard.NarrowedType) {
			return
		}

		// The then-branch assigned a new value. Compute the else-branch type.
		// For the else branch, the condition was false, so the member has the
		// "original type minus the guard type" (e.g., string[] | null minus null = string[]).
		elseType := c.resolveMemberExpressionOriginalType(varName)
		if elseType != nil {
			// Remove the guard type from the original type to get the else-branch type
			elseType = c.subtractTypeFromUnion(elseType, typeGuard.NarrowedType)
		}

		if elseType == nil {
			// Can't determine else type — use the then type as best effort
			elseType = thenType
		}

		// For member expressions, the merged type is the else-branch type (declared minus guard).
		// The then-branch assignment was validated against the declared type, so its value
		// is always a subtype. Using elseType avoids contamination from type inference
		// artifacts (e.g., [] typed as unknown[] instead of contextually as T[]).
		mergedType := elseType

		// Apply the merged narrowing
		mergedEnv := NewEnclosedEnvironment(originalEnv)
		for k, v := range originalEnv.narrowings {
			mergedEnv.narrowings[k] = v
		}
		mergedEnv.narrowings[varName] = mergedType
		c.env = mergedEnv
		if checkerDebug {
			debugPrintf("// [MergePostIf] Merged member '%s': then=%s, else=%s → %s\n",
				varName, thenType.String(), elseType.String(), mergedType.String())
		}
	}
}

// falsyGuardKey is the narrowing key of the reference tested by `if (!ref)`,
// or "" when the condition has another shape.
func falsyGuardKey(condition parser.Expression) string {
	prefix, ok := condition.(*parser.PrefixExpression)
	if !ok || prefix.Operator != "!" {
		return ""
	}
	switch prefix.Right.(type) {
	case *parser.Identifier, *parser.MemberExpression:
		return expressionToNarrowingKey(prefix.Right)
	}
	return ""
}

// narrowedTypeIn is the type env gives key: a variable's type, or a member
// chain's narrowing.
func narrowedTypeIn(env *Environment, key string) types.Type {
	if env == nil {
		return nil
	}
	if strings.Contains(key, ".") {
		return env.narrowings[key]
	}
	if info, ok := env.symbols[key]; ok {
		return info.Type
	}
	return nil
}

// seedFalsyGuardEnv is a scope that holds ref's current type for the
// consequence of `if (!ref)`, so assignments there do not touch the enclosing
// declaration. It returns nil when ref's type is not known.
func (c *Checker) seedFalsyGuardEnv(key string, condition parser.Expression) *Environment {
	prefix := condition.(*parser.PrefixExpression)
	env := NewEnclosedEnvironment(c.env)
	if !strings.Contains(key, ".") {
		t, isConst, found := c.env.Resolve(key)
		if !found || t == nil {
			return nil
		}
		env.Define(key, t, isConst)
		return env
	}
	t := prefix.Right.GetComputedType()
	if t == nil {
		return nil
	}
	env.narrowings[key] = t
	return env
}

// mergePostIfFalsy joins the branches of `if (!ref) { ...ref = value... }`
// when the consequence falls through: afterwards ref is what the consequence
// assigned or, if the condition was false, its truthy type. before is the
// narrowing the consequence started with.
func (c *Checker) mergePostIfFalsy(originalEnv, narrowedEnv *Environment, condition parser.Expression, before types.Type) {
	key := falsyGuardKey(condition)
	if key == "" || narrowedEnv == nil || before == nil {
		return
	}
	thenType := narrowedTypeIn(narrowedEnv, key)
	if thenType == nil || c.typesEqual(thenType, before) {
		return
	}
	truthyEnv := c.applyInvertedTruthinessNarrowing(condition)
	elseType := narrowedTypeIn(truthyEnv, key)
	if elseType == nil {
		return
	}
	merged := c.computeMergedType(thenType, elseType)
	if strings.Contains(key, ".") {
		mergedEnv := NewEnclosedEnvironment(originalEnv)
		for k, v := range originalEnv.narrowings {
			mergedEnv.narrowings[k] = v
		}
		mergedEnv.narrowings[key] = merged
		c.env = mergedEnv
		return
	}
	_, isConst, _ := originalEnv.Resolve(key)
	mergedEnv := NewEnclosedEnvironment(originalEnv)
	mergedEnv.Define(key, merged, isConst)
	c.env = mergedEnv
}

// resolveMemberExpressionOriginalType resolves the declared type of a member expression
// from its narrowing key (e.g., "this._tools" → string[] | null from the class property).
func (c *Checker) resolveMemberExpressionOriginalType(key string) types.Type {
	// Split the key into parts: "this._tools" → ["this", "_tools"]
	parts := splitNarrowingKey(key)
	if len(parts) < 2 {
		return nil
	}

	// Resolve the root identifier type
	var rootType types.Type
	if parts[0] == "this" {
		rootType = c.currentThisType
	} else {
		rootType, _, _ = c.env.Resolve(parts[0])
	}
	if rootType == nil {
		return nil
	}

	// Walk through property chain
	currentType := rootType
	for i := 1; i < len(parts); i++ {
		currentType = c.rel.GetWidenedType(currentType)
		if currentType == types.Any {
			// A property of any is any, whatever a guard narrowed it to
			// (#706: `if (o.x === undefined) o.x = 5` with o: any).
			return types.Any
		}
		currentType = c.refPropertyType(currentType, parts[i], 0)
		if currentType == nil {
			return nil
		}
	}
	return currentType
}

// refPropertyType is the declared type of a reference's property: an
// optional one adds undefined. Of an intersection it is the one part
// declaring it (`Omit<A, 'socket'> & { socket?: S }`), of a union every
// member's; nil when that is not known.
func (c *Checker) refPropertyType(t types.Type, name string, depth int) types.Type {
	if depth > 8 {
		return nil
	}
	switch tt := c.expandIfMappedType(types.GetEffectiveType(t)).(type) {
	case *types.ObjectType:
		propType, exists := tt.Props()[name]
		if !exists {
			// Inherited members (a property of a generic base class).
			propType, exists = tt.EffectiveProperty(name)
		}
		if !exists {
			return nil
		}
		if tt.IsPropertyOptional(name) {
			propType = types.NewUnionType(propType, types.Undefined)
		}
		return propType
	case *types.IntersectionType:
		var found types.Type
		for _, part := range tt.Types {
			if pt := c.refPropertyType(part, name, depth+1); pt != nil {
				if found != nil {
					return nil
				}
				found = pt
			}
		}
		return found
	case *types.UnionType:
		members := make([]types.Type, len(tt.Types))
		for i, m := range tt.Types {
			if members[i] = c.refPropertyType(m, name, depth+1); members[i] == nil {
				return nil
			}
		}
		return types.NewUnionType(members...)
	}
	return nil
}

// splitNarrowingKey splits a narrowing key like "this._tools" into ["this", "_tools"].
func splitNarrowingKey(key string) []string {
	var parts []string
	start := 0
	for i, ch := range key {
		if ch == '.' {
			parts = append(parts, key[start:i])
			start = i + 1
		}
	}
	parts = append(parts, key[start:])
	return parts
}

// subtractTypeFromUnion removes a specific type from a union type.
// E.g., subtractTypeFromUnion(string | null, null) → string
func (c *Checker) subtractTypeFromUnion(original types.Type, toRemove types.Type) types.Type {
	unionType, ok := original.(*types.UnionType)
	if !ok {
		// Not a union — if it equals the type to remove, return never
		if c.typesEqual(original, toRemove) {
			return types.Never
		}
		return original
	}

	var remaining []types.Type
	for _, member := range unionType.Types {
		if !c.typesEqual(member, toRemove) {
			remaining = append(remaining, member)
		}
	}

	if len(remaining) == 0 {
		return types.Never
	}
	if len(remaining) == 1 {
		return remaining[0]
	}
	return types.NewUnionType(remaining...)
}

// computeMergedType creates a union of two types, simplifying when possible.
func (c *Checker) computeMergedType(t1, t2 types.Type) types.Type {
	// If they're the same type, no union needed
	if c.typesEqual(t1, t2) {
		return t1
	}
	// If one is assignable to the other, use the wider type
	if c.rel.IsAssignable(t1, t2) {
		return t2
	}
	if c.rel.IsAssignable(t2, t1) {
		return t1
	}
	// Create a union
	return types.NewUnionType(t1, t2)
}

// typesEqual checks if two types are structurally equal.
func (c *Checker) typesEqual(t1, t2 types.Type) bool {
	if t1 == t2 {
		return true
	}
	if t1 == nil || t2 == nil {
		return false
	}
	return t1.String() == t2.String()
}

// updateNarrowingInChain walks up the environment chain to find and update a member
// expression narrowing. This is used when assignments like this._tools = [...] happen
// inside narrowed scopes, so the narrowing map reflects the assigned type.
func (c *Checker) updateNarrowingInChain(key string, typ types.Type) {
	current := c.env
	for current != nil {
		if current.narrowings != nil {
			if _, exists := current.narrowings[key]; exists {
				current.narrowings[key] = typ
				if checkerDebug {
					debugPrintf("// [updateNarrowingInChain] Updated '%s' to '%s'\n", key, typ.String())
				}
				return
			}
		}
		current = current.outer
	}
}

// blockAlwaysTerminates checks if a block or statement always terminates control flow
// (via return, throw, break, continue). This is used for control flow narrowing.
func blockAlwaysTerminates(node parser.Node) bool {
	if node == nil {
		return false
	}

	switch n := node.(type) {
	case *parser.ReturnStatement:
		return true
	case *parser.ThrowStatement:
		return true
	case *parser.BreakStatement:
		return true
	case *parser.ContinueStatement:
		return true
	case *parser.ExpressionStatement:
		// A call of a function declared to return never does not return.
		if call, ok := n.Expression.(*parser.CallExpression); ok {
			if fn, ok := call.Function.GetComputedType().(*types.ObjectType); ok && len(fn.CallSigs()) > 0 {
				for _, sig := range fn.CallSigs() {
					if sig.ReturnType != types.Never {
						return false
					}
				}
				return true
			}
		}
		return false
	case *parser.BlockStatement:
		// A block terminates if its last statement terminates
		if len(n.Statements) == 0 {
			return false
		}
		return blockAlwaysTerminates(n.Statements[len(n.Statements)-1])
	case *parser.IfStatement:
		// If statement terminates only if BOTH branches terminate
		if n.Alternative == nil {
			return false
		}
		return blockAlwaysTerminates(n.Consequence) && blockAlwaysTerminates(n.Alternative)
	default:
		return false
	}
}

// isNarrowingMarker reports whether t is one of the synthetic marker types a
// type guard uses to filter union members rather than a real narrowed type.
func isNarrowingMarker(t types.Type) bool {
	switch t.(type) {
	case *types.ObjectTypeMarker, *types.PropertyExistenceMarker:
		return true
	}
	return false
}

// narrowNonNullish narrows a truthy reference to non-nullish. For an optional
// chain that covers every receiver in it too: when `a.b?.c` is truthy, `a.b`
// was not nullish and `a.b.c` is not either (#635).
func (c *Checker) narrowNonNullish(expr parser.Expression) *Environment {
	switch e := expr.(type) {
	case *parser.Identifier:
		return c.applyTruthinessNarrowing(e.Value)
	case *parser.MemberExpression:
		return c.applyMemberTruthinessNarrowing(e)
	case *parser.OptionalChainingExpression:
		receiverEnv := c.narrowNonNullish(e.Object)
		key := expressionToNarrowingKey(e)
		if key == "" {
			return receiverEnv
		}
		saved := c.env
		if receiverEnv != nil {
			c.env = receiverEnv
		}
		defer func() { c.env = saved }()
		c.visit(e)
		t := e.GetComputedType()
		if t == nil {
			return receiverEnv
		}
		nonNullish := types.RemoveNullishTypes(t)
		if nonNullish == nil || nonNullish == types.Never || nonNullish.Equals(t) {
			return receiverEnv
		}
		env := NewEnclosedEnvironment(c.env)
		env.narrowings[key] = nonNullish
		return env
	}
	return nil
}

// falsyNullishGuard models `!x` for a variable whose type is an object type
// plus null/undefined: the only falsy values it can hold are the nullish
// members, so the condition holding is equivalent to `x` being nullish.
// Variables with a primitive member (`""`, `0`) are left to the plain
// truthiness handling, since falsy there is not just nullish.
func (c *Checker) falsyNullishGuard(name string) *TypeGuard {
	t, _, found := c.env.Resolve(name)
	if !found || t == nil {
		return nil
	}
	union, ok := t.(*types.UnionType)
	if !ok {
		return nil
	}
	var nullish []types.Type
	for _, member := range union.Types {
		switch member {
		case types.Null, types.Undefined:
			nullish = append(nullish, member)
		default:
			if !c.isObjectLikeType(c.resolveTypeAlias(member)) {
				return nil
			}
		}
	}
	if len(nullish) == 0 || len(nullish) == len(union.Types) {
		return nil
	}
	return &TypeGuard{VariableName: name, NarrowedType: types.NewUnionType(nullish...)}
}

// isUnitType reports whether t has exactly one value: a literal type, null or
// undefined.
func isUnionTypeValue(t types.Type) bool {
	_, ok := t.(*types.UnionType)
	return ok
}

func isUnitType(t types.Type) bool {
	if t == types.Null || t == types.Undefined {
		return true
	}
	switch t.(type) {
	case *types.LiteralType, *types.EnumMemberType:
		return true
	}
	return false
}

// applyAssertionNarrowing narrows for the rest of the enclosing block after an
// expression statement that calls an assertion function: the call returning
// means `asserts x is T` held (or, for a bare `asserts x`, that x is truthy).
func (c *Checker) applyAssertionNarrowing(expr parser.Expression) {
	call, ok := expr.(*parser.CallExpression)
	if !ok {
		return
	}
	functionType := call.Function.GetComputedType()
	if ident, ok := call.Function.(*parser.Identifier); ok {
		if envType, _, found := c.env.Resolve(ident.Value); found {
			functionType = envType
		}
	}
	if functionType == nil {
		return
	}
	predSig := extractTypePredicateFromType(functionType)
	if predSig == nil || predSig.predicate == nil || !predSig.predicate.Asserts {
		return
	}
	guard := c.detectTypeGuard(call)
	if guard == nil {
		return
	}
	var env *Environment
	if predSig.predicate.Type == types.Unknown {
		if !strings.Contains(guard.VariableName, ".") {
			env = c.applyTruthinessNarrowing(guard.VariableName)
		}
	} else {
		env = c.applyTypeNarrowing(guard)
	}
	if env != nil {
		c.env = env
	}
}

// isDerivedFrom is tsc's isTypeDerivedFrom for instanceof narrowing: a type
// parameter through its constraint, a class instance when the target class
// is in its base chain, and an object type assignable to a non-class target.
func (c *Checker) isDerivedFrom(t, target types.Type) bool {
	switch tt := t.(type) {
	case *types.TypeParameterType:
		if tt.Parameter == nil || tt.Parameter.Constraint == nil {
			return false
		}
		return c.isDerivedFrom(tt.Parameter.Constraint, target)
	case *types.IntersectionType:
		for _, m := range tt.Types {
			if c.isDerivedFrom(m, target) {
				return true
			}
		}
		return false
	case *types.ObjectType:
		to, ok := target.(*types.ObjectType)
		if !ok {
			return c.rel.IsAssignable(t, target)
		}
		if !to.IsClassInstance() {
			return c.rel.IsAssignable(t, target)
		}
		return classChainContains(tt, to, 0)
	}
	return false
}

func classChainContains(t, target *types.ObjectType, depth int) bool {
	if t == target || (t.IsClassInstance() && t.GetClassName() != "" && t.GetClassName() == target.GetClassName()) {
		return true
	}
	if depth > 32 {
		return false
	}
	for _, b := range t.Bases() {
		if bo, ok := b.(*types.ObjectType); ok && classChainContains(bo, target, depth+1) {
			return true
		}
	}
	return false
}

// invertedConditionEnv narrows for a condition being false: `A || B` is A
// false and then B false; `A && B` is A false, or A true and then B false
// (each binding the union of the two). nil if nothing narrows.
func (c *Checker) invertedConditionEnv(cond parser.Expression) *Environment {
	base := c.env
	defer func() { c.env = base }()
	if lg, ok := cond.(*parser.InfixExpression); ok {
		switch lg.Operator {
		case "||":
			left := c.invertedConditionEnv(lg.Left)
			if left != nil {
				c.env = left
			}
			right := c.invertedConditionEnv(lg.Right)
			if right != nil {
				return right
			}
			return left
		case "&&":
			notLeft := c.invertedConditionEnv(lg.Left)
			pos := c.applyTypeNarrowingFromCondition(lg.Left)
			if pos != nil {
				c.env = pos
			}
			notRight := c.invertedConditionEnv(lg.Right)
			c.env = base
			if notLeft == nil || notRight == nil {
				return nil
			}
			left := narrowedBindings(notLeft, base)
			right := narrowedBindings(notRight, base)
			var result *Environment
			for name, lt := range left {
				rt, ok := right[name]
				if !ok {
					continue
				}
				_, isConst, found := base.Resolve(name)
				if !found {
					continue
				}
				if result == nil {
					result = NewEnclosedEnvironment(base)
				}
				result.Define(name, types.NewUnionType(lt, rt), isConst)
			}
			return result
		}
	}
	if guard := c.detectTypeGuard(cond); guard != nil {
		return c.applyInvertedTypeNarrowing(guard)
	}
	return nil
}

// unknownWithoutNullish is unknown, seen as `{} | null | undefined`, without
// the null and undefined members of removed; nil unless removed is made of
// null and undefined only.
func (c *Checker) unknownWithoutNullish(removed types.Type) types.Type {
	if !c.strictNullChecks || removed == nil {
		return nil
	}
	members := []types.Type{removed}
	if u, ok := removed.(*types.UnionType); ok {
		members = u.Types
	}
	dropNull, dropUndefined := false, false
	for _, m := range members {
		switch m {
		case types.Null:
			dropNull = true
		case types.Undefined:
			dropUndefined = true
		default:
			return nil
		}
	}
	rest := []types.Type{types.NewObjectType()}
	if !dropNull {
		rest = append(rest, types.Null)
	}
	if !dropUndefined {
		rest = append(rest, types.Undefined)
	}
	return types.NewUnionType(rest...)
}

func isObjectMarker(t types.Type) bool {
	_, ok := t.(*types.ObjectTypeMarker)
	return ok
}

// isTypeofPrimitive reports whether t is a primitive a typeof guard names.
func isTypeofPrimitive(t types.Type) bool {
	switch t {
	case types.Number, types.String, types.Boolean, types.BigInt, types.Symbol:
		return true
	}
	return false
}

// allOfTypeof reports whether every value of t has the typeof primitive p:
// p itself, its literals, or a union of them.
func (c *Checker) allOfTypeof(t, p types.Type) bool {
	if u, ok := t.(*types.UnionType); ok {
		for _, m := range u.Types {
			if !c.allOfTypeof(m, p) {
				return false
			}
		}
		return len(u.Types) > 0
	}
	if t == p {
		return true
	}
	if _, isLit := t.(*types.LiteralType); isLit {
		return c.rel.GetWidenedType(t) == p
	}
	return false
}

// memberValueGuard turns a discriminant guard (`x.p === "A"`) into a guard
// on the property reference x.p itself.
func memberValueGuard(guard *TypeGuard) *TypeGuard {
	return &TypeGuard{
		VariableName: guard.VariableName + "." + guard.DiscriminantProp,
		NarrowedType: guard.DiscriminantValue,
		IsNegated:    guard.IsNegated,
	}
}

// narrowsAsMemberValue reports whether a discriminant guard on a value that
// is not a union narrows the property reference instead: an object whose
// property is declared with a union type.
func (c *Checker) narrowsAsMemberValue(guard *TypeGuard, objectType types.Type) bool {
	if _, isUnion := objectType.(*types.UnionType); isUnion {
		return false
	}
	if _, isObj := objectType.(*types.ObjectType); !isObj {
		return false
	}
	_, isUnionProp := c.resolveMemberExpressionOriginalType(guard.VariableName + "." + guard.DiscriminantProp).(*types.UnionType)
	return isUnionProp
}

// memberRefType is the current type of a member chain: its narrowing in an
// enclosing scope, else its declared type.
func (c *Checker) memberRefType(key string) types.Type {
	if t := typeOfRefIn(c.env, key); t != nil && !isNarrowingMarker(t) {
		return t
	}
	return c.resolveMemberExpressionOriginalType(key)
}

// instanceofDerivedMembers keeps the members of a union an instanceof guard
// for a class instance type is derived from (B<T> for `instanceof B` with B
// generic, whose guard type is B<any>); nil when none is.
func (c *Checker) instanceofDerivedMembers(u *types.UnionType, guard *TypeGuard) types.Type {
	if !guard.Instanceof {
		return nil
	}
	if to, ok := guard.NarrowedType.(*types.ObjectType); !ok || !to.IsClassInstance() {
		return nil
	}
	var kept []types.Type
	for _, m := range u.Types {
		if c.isDerivedFrom(m, guard.NarrowedType) {
			kept = append(kept, m)
		}
	}
	switch len(kept) {
	case 0:
		return nil
	case 1:
		return kept[0]
	}
	return types.NewUnionType(kept...)
}

// applyGuardPair applies a guard and then, in the environment it gives, the
// guard it implies (guard.Also), the same way round.
func (c *Checker) applyGuardPair(guard *TypeGuard, apply func(*TypeGuard) *Environment) *Environment {
	main := *guard
	main.Also = nil
	env := apply(&main)
	saved := c.env
	if env != nil {
		c.env = env
	}
	also := apply(guard.Also)
	c.env = saved
	if also != nil {
		return also
	}
	return env
}

// nullishDiscriminantGuard is the discriminant guard `x.p === undefined` (or
// null) implies for x when x is a union whose members all declare p and p
// has a unit type in at least one of them (tsc narrows both the reference
// and, by discriminant, its object). nil otherwise.
func (c *Checker) nullishDiscriminantGuard(member parser.Expression, value types.Type, negated bool) *TypeGuard {
	if value != types.Undefined && value != types.Null {
		return nil
	}
	me, ok := member.(*parser.MemberExpression)
	if !ok {
		return nil
	}
	prop, ok := me.Property.(*parser.Identifier)
	if !ok {
		return nil
	}
	baseKey := expressionToNarrowingKey(me.Object)
	if baseKey == "" {
		return nil
	}
	var baseType types.Type
	if id, isIdent := me.Object.(*parser.Identifier); isIdent {
		baseType, _, _ = c.env.Resolve(id.Value)
	} else {
		baseType = c.memberRefType(baseKey)
	}
	u, ok := baseType.(*types.UnionType)
	if !ok {
		return nil
	}
	unit := false
	for _, m := range u.Types {
		// A member may be an intersection (X & { a: undefined }).
		pt, _, has := c.discriminantProperty(m, prop.Value)
		if !has {
			return nil
		}
		switch pt.(type) {
		case *types.LiteralType:
			unit = true
		}
		if pt == types.Undefined || pt == types.Null {
			unit = true
		}
	}
	if !unit {
		return nil
	}
	return &TypeGuard{
		VariableName:      baseKey,
		IsNegated:         negated,
		DiscriminantProp:  prop.Value,
		DiscriminantValue: value,
	}
}

// thisBaseKey binds, next to the "this" narrowing binding, the this type that
// binding narrows, so a nested function with its own `this` does not see it.
const thisBaseKey = "this#base"

// narrowedThisType is the type of a `this` expression: the current this type
// as narrowed by guards on `this` (`this instanceof C`, `isC(this)`), which
// arrow functions inherit. The first use in a this scope binds "this" so the
// identifier narrowing machinery can narrow it like a const.
func (c *Checker) narrowedThisType() types.Type {
	base, _, found := c.env.Resolve(thisBaseKey)
	if found && base == c.currentThisType {
		if t, _, ok := c.env.Resolve("this"); ok && t != nil {
			return t
		}
	}
	if c.currentThisType != types.Any {
		if _, own := c.env.symbols["this"]; !own {
			c.env.Define("this", c.currentThisType, true)
			c.env.Define(thisBaseKey, c.currentThisType, true)
		}
	}
	return c.currentThisType
}

// falsyDiscriminant is the DiscriminantValue of `!x.p`: it matches the
// members whose p can be falsy.
var falsyDiscriminant = types.NewObjectType()

// falsyDiscriminantGuard narrows x by `!x.p` when p is a discriminant of
// x's union whose every member has a literal p (`!result.ok` picks
// { ok: false }): the members whose p can be falsy, and in the false branch
// the others.
func (c *Checker) falsyDiscriminantGuard(member *parser.MemberExpression) *TypeGuard {
	prop, ok := member.Property.(*parser.Identifier)
	if !ok {
		return nil
	}
	baseKey := expressionToNarrowingKey(member.Object)
	if baseKey == "" {
		return nil
	}
	union, ok := c.memberRefType(baseKey).(*types.UnionType)
	if !ok {
		return nil
	}
	for _, m := range union.Types {
		obj, ok := c.resolveObjectTypeForNarrowing(m)
		if !ok {
			return nil
		}
		if p, has := obj.Props()[prop.Value]; !has || !isUnitType(p) || obj.IsPropertyOptional(prop.Value) {
			return nil
		}
	}
	return &TypeGuard{VariableName: baseKey, DiscriminantProp: prop.Value, DiscriminantValue: falsyDiscriminant}
}

// inKeyRecordNarrowing is tsc's narrowTypeByInKeyword when no constituent of
// t declares key: `key in x` narrows x to `T & Record<key, unknown>`. It is
// nil when the narrowing does not apply (any, unknown, a symbol key, or a
// constituent that may have the key).
func (c *Checker) inKeyRecordNarrowing(t types.Type, key string) types.Type {
	if t == types.Any || t == types.Unknown || key == "" || key == "[[Symbol]]" {
		return nil
	}
	members := []types.Type{t}
	if u, ok := t.(*types.UnionType); ok {
		members = u.Types
	}
	for _, m := range members {
		if m == types.Any || m == types.Unknown || c.typeHasProperty(m, key) {
			return nil
		}
		if obj, ok := c.resolveStructural(m).(*types.ObjectType); ok && stringIndexValueType(obj) != nil {
			return nil
		}
	}
	record, ok := c.lookupTypeNoPending("Record").(*types.GenericType)
	if !ok {
		return nil
	}
	return types.NewIntersectionType(t, c.instantiateGenericType(record, []types.Type{&types.LiteralType{Value: vm.String(key)}, types.Unknown}, nil))
}
