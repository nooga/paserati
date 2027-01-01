package checker

import (
	"fmt"
	"github.com/nooga/paserati/pkg/errors"
	"github.com/nooga/paserati/pkg/lexer"
	"slices"
	"strings"

	"github.com/nooga/paserati/pkg/parser"
	"github.com/nooga/paserati/pkg/types"
	"github.com/nooga/paserati/pkg/vm"
)

func (c *Checker) validateComputedPropertyNameType(expr parser.Expression, errorNode parser.Node) {
	keyExprType := expr.GetComputedType()
	if keyExprType == nil {
		return
	}
	if !c.isValidComputedPropertyNameType(keyExprType) {
		c.addErrorWithCode(errorNode, errors.TS2464, "A computed property name must be of type 'string', 'number', 'symbol', or 'any'.")
	}
}

// reportThisInComputedName reports `this` in a class member's computed name
// (TS2465): it is evaluated outside any instance. Arrow functions do not bind
// their own `this`, so they are searched too.
func (c *Checker) reportThisInComputedName(expr parser.Expression) {
	var walk func(n parser.Node)
	walk = func(n parser.Node) {
		switch x := n.(type) {
		case *parser.ThisExpression:
			c.addErrorWithCode(x, errors.TS2465, "'this' cannot be referenced in a computed property name.")
			return
		case *parser.FunctionLiteral, *parser.ShorthandMethod, *parser.ClassExpression:
			return
		}
		forEachChildInScope(n, walk)
	}
	walk(expr)
}

// isValidComputedPropertyNameType is tsc's checkComputedPropertyName rule:
// the key's type must be assignable to string | number | symbol.
func (c *Checker) isValidComputedPropertyNameType(t types.Type) bool {
	if t == nil || t == types.Any {
		return true
	}
	if t == types.Null || t == types.Undefined {
		return false
	}
	return c.rel.IsAssignable(t, types.NewUnionType(types.String, types.Number, types.Symbol))
}

func (c *Checker) checkArrayLiteral(node *parser.ArrayLiteral) {
	generalizedElementTypes := []types.Type{} // Store generalized types
	for _, elemNode := range node.Elements {
		c.visit(elemNode) // Visit element to compute its type
		elemType := elemNode.GetComputedType()
		if elemType == nil {
			elemType = types.Any
		} // Handle error

		// Handle spread elements specially
		if spreadElem, isSpread := elemNode.(*parser.SpreadElement); isSpread {
			// For spread elements, extract the element type from the array
			elemType = stripReadonlyArrays(elemType)
			if arrayType, isArray := elemType.(*types.ArrayType); isArray {
				// Use the element type of the spread array
				generalizedType := c.widenSpread(arrayType.ElementType)
				generalizedElementTypes = append(generalizedElementTypes, generalizedType)
			} else if c.isSpreadableIterableType(elemType) {
				generalizedElementTypes = append(generalizedElementTypes, c.widenSpread(c.getSpreadElementType(elemType)))
			} else if elemType == types.Any {
				// Spread of 'any' contributes 'any' element type
				generalizedElementTypes = append(generalizedElementTypes, types.Any)
			} else {
				// Error case - spread of non-array: issue a clear compile error
				c.reportNotIterable(spreadElem.Argument, elemType)
				generalizedElementTypes = append(generalizedElementTypes, types.Any)
			}
		} else {
			// Regular element
			generalizedType := c.widenElement(elemNode, elemType)
			generalizedElementTypes = append(generalizedElementTypes, generalizedType)
		}
	}

	// Determine the element type for the array using the GENERALIZED types.
	var finalElementType types.Type
	if len(generalizedElementTypes) == 0 {
		finalElementType = types.Unknown
	} else {
		c.readJoined(generalizedElementTypes...)
		// Use NewUnionType to flatten/uniquify GENERALIZED element types
		finalElementType = types.NewUnionType(c.withoutBasedLiterals(generalizedElementTypes)...)
		// NewUnionType should simplify if all generalized types are identical
	}

	// Create the ArrayType
	arrayType := &types.ArrayType{ElementType: finalElementType}

	// Set the computed type for the ArrayLiteral node itself
	node.SetComputedType(arrayType)

	if checkerDebug {
		debugPrintf("// [Checker ArrayLit] Computed ElementType: %s, Full ArrayType: %s\n", finalElementType.String(), arrayType.String())
	}
}

// widenSpread is the widened type of the elements a spread adds to an array
// literal. A type parameter is not widened to its constraint.
func (c *Checker) widenSpread(t types.Type) types.Type {
	if _, ok := t.(*types.TypeParameterType); ok {
		return t
	}
	return c.rel.DeeplyWidenType(t)
}

// checkArrayLiteralWithContext checks array literals with contextual type information
func (c *Checker) checkArrayLiteralWithContext(node *parser.ArrayLiteral, context *ContextualType) {
	expectedType := context.ExpectedType
	if only := soleArrayMember(expectedType); only != nil {
		// `ReadonlyArray<T> | null = []`: the array member is the context.
		expectedType = only
	}
	// ownElements: the literal is typed by its own elements when they don't
	// fit the context, and whoever uses the literal relates the whole of it.
	ownElements := context.Asserted || context.OneOf || context.OfParameter
	expectedType = stripReadonlyArrays(expectedType)
	ofIterable := false
	if elem := iterableElementContext(expectedType); elem != nil {
		expectedType, ownElements, ofIterable = &types.ArrayType{ElementType: elem}, true, true
	}
	if checkerDebug {
		debugPrintf("// [Checker ArrayLitContext] Expected type: %T (%s)\n", expectedType, expectedType.String())
	}
	if tuples := unionTupleMembers(expectedType); len(tuples) > 1 && !hasTopLevelSpread(node) {
		c.checkArrayLiteralInTupleUnion(node, tuples)
		return
	}

	// Check if expected type is a tuple type
	if tupleType, isTuple := expectedType.(*types.TupleType); isTuple {
		if checkerDebug {
			debugPrintf("// [Checker ArrayLitContext] Expected tuple with %d element types\n", len(tupleType.ElementTypes))
		}

		// For tuple context, check if we have enough elements
		// Count required (non-optional) elements
		minRequired := 0
		for i := 0; i < len(tupleType.ElementTypes); i++ {
			if tupleType.OptionalElements == nil || i >= len(tupleType.OptionalElements) || !tupleType.OptionalElements[i] {
				minRequired = i + 1
			}
		}

		hasRestElement := tupleType.RestElementType != nil
		if hasTopLevelSpread(node) {
			c.checkTupleLiteralWithSpreads(node, tupleType)
			return
		}
		maxAllowed := len(tupleType.ElementTypes)
		if hasRestElement {
			maxAllowed = -1 // No upper limit with rest element
		}

		// A literal of the wrong length is still a tuple (`[string, number,
		// number]`), which is what the mismatch then reports.
		if tooShort := len(node.Elements) < minRequired; tooShort || (maxAllowed >= 0 && len(node.Elements) > maxAllowed) {
			hasSpread := false
			for _, elem := range node.Elements {
				if _, isSpread := elem.(*parser.SpreadElement); isSpread {
					hasSpread = true
				}
			}
			if !hasSpread {
				elemTypes := make([]types.Type, len(node.Elements))
				for i, elemNode := range node.Elements {
					var ctx *ContextualType
					if i < len(tupleType.ElementTypes) {
						ctx = &ContextualType{ExpectedType: tupleType.ElementTypes[i], IsContextual: true}
					}
					if ctx != nil {
						c.visitWithContext(elemNode, ctx)
					} else {
						c.visit(elemNode)
					}
					et := elemNode.GetComputedType()
					if et == nil {
						et = types.Any
					}
					if lit, ok := et.(*types.LiteralType); ok {
						et = c.widenElement(elemNode, lit)
					}
					elemTypes[i] = et
				}
				node.SetComputedType(&types.TupleType{ElementTypes: elemTypes})
				return
			}
		}

		// Check element count
		if len(node.Elements) < minRequired {
			if checkerDebug {
				debugPrintf("// [Checker ArrayLitContext] Not enough elements: expected at least %d, got %d. Using regular array checking.\n", minRequired, len(node.Elements))
			}
			c.checkArrayLiteral(node)
			return
		}
		if maxAllowed >= 0 && len(node.Elements) > maxAllowed {
			if checkerDebug {
				debugPrintf("// [Checker ArrayLitContext] Too many elements: expected at most %d, got %d. Using regular array checking.\n", maxAllowed, len(node.Elements))
			}
			c.checkArrayLiteral(node)
			return
		}

		// Check each element against the corresponding tuple element type
		elementTypesMatch := true
		for i, elemNode := range node.Elements {
			var expectedElemType types.Type

			if i < len(tupleType.ElementTypes) {
				// Fixed element
				expectedElemType = tupleType.ElementTypes[i]
			} else if hasRestElement {
				// Rest element - for [...number[]], each rest element should be number
				if arrayType, ok := tupleType.RestElementType.(*types.ArrayType); ok {
					expectedElemType = arrayType.ElementType
				} else {
					// Fallback if rest element is not an array type
					expectedElemType = tupleType.RestElementType
				}
			} else {
				// Should not happen - we checked count above
				elementTypesMatch = false
				break
			}

			// Use contextual typing for each element
			c.visitWithContext(elemNode, &ContextualType{
				ExpectedType: expectedElemType,
				IsContextual: true,
				Asserted:     context.Asserted,
				OfParameter:  context.OfParameter,
			})

			actualElemType := elemNode.GetComputedType()
			if actualElemType == nil {
				actualElemType = types.Any
			}

			// Check if the element type is assignable to the expected tuple element type
			if !c.rel.IsAssignable(actualElemType, expectedElemType) {
				elementTypesMatch = false
				if checkerDebug {
					debugPrintf("// [Checker ArrayLitContext] Element %d type mismatch: expected %s, got %s\n", i, expectedElemType.String(), actualElemType.String())
				}
			}
		}

		if elementTypesMatch {
			// All elements match: a tuple of the elements' own (contextually
			// typed) types, as in tsc, so `T extends [Some, ...Some[]]`
			// infers [A, B] from [a, b] rather than its constraint.
			elemTypes := make([]types.Type, len(node.Elements))
			for i, elemNode := range node.Elements {
				if elemTypes[i] = elemNode.GetComputedType(); elemTypes[i] == nil {
					elemTypes[i] = types.Any
				}
				ctx := tupleElementAt(tupleType, i)
				if mentionsTypeofType(ctx) {
					// A hoisted function read before `type K = typeof k`
					// resolves: the element keeps its contextual type,
					// which relates once k is typed.
					elemTypes[i] = ctx
					continue
				}
				if lit, ok := elemTypes[i].(*types.LiteralType); ok && !literalKeptByContext(lit, ctx) {
					elemTypes[i] = c.widenElement(node.Elements[i], lit)
				}
			}
			node.SetComputedType(&types.TupleType{ElementTypes: elemTypes})
			if checkerDebug {
				debugPrintf("// [Checker ArrayLitContext] All elements match tuple. Set type to: %s\n", tupleType.String())
			}
			return
		} else {
			// Still a tuple of what its elements are, as in tsc: the
			// mismatching element is then reported, and the others keep
			// their contextual types (`[[v], [null, ...reg]]`).
			if !hasTopLevelSpread(node) {
				elemTypes := make([]types.Type, len(node.Elements))
				for i, elemNode := range node.Elements {
					if elemTypes[i] = elemNode.GetComputedType(); elemTypes[i] == nil {
						elemTypes[i] = types.Any
					} else if context.OfParameter {
						elemTypes[i] = c.widenKept(c.keepContextLiterals(elemTypes[i], tupleElementAt(tupleType, i), 0))
					}
				}
				node.SetComputedType(&types.TupleType{ElementTypes: elemTypes})
				return
			}
			debugPrintf("// [Checker ArrayLitContext] Element types don't match tuple. Falling back to regular array checking.\n")
			c.checkArrayLiteral(node)
			return
		}
	}

	// Check if expected type is an array type
	if arrayType, isArray := expectedType.(*types.ArrayType); isArray {
		if checkerDebug {
			debugPrintf("// [Checker ArrayLitContext] Expected array with element type: %s\n", arrayType.ElementType.String())
		}

		// Check each element against the expected element type
		fits := true
		for _, elemNode := range node.Elements {
			// Handle spread elements specially
			if _, isSpread := elemNode.(*parser.SpreadElement); isSpread {
				// For spread elements, visit without context first to get the spread type
				c.visit(elemNode)
				spreadType := elemNode.GetComputedType()
				if spreadType == nil {
					spreadType = types.Any
				}
				spreadType = stripReadonlyArrays(spreadType)

				// Validate that the spread array's element type is assignable to expected element type
				if ownElements {
					fits = fits && c.rel.IsAssignable(c.getSpreadElementType(spreadType), arrayType.ElementType)
				} else if spreadArrayType, isArray := spreadType.(*types.ArrayType); isArray {
					if !c.rel.IsAssignable(spreadArrayType.ElementType, arrayType.ElementType) {
						c.addErrorAtStart(elemNode, errors.TS2322, fmt.Sprintf("Type '%s' is not assignable to type '%s'.",
							spreadArrayType.ElementType.String(), arrayType.ElementType.String()))
					}
				} else if c.isSpreadableIterableType(spreadType) {
					spreadElementType := c.getSpreadElementType(spreadType)
					if !c.rel.IsAssignable(spreadElementType, arrayType.ElementType) {
						c.addErrorAtStart(elemNode, errors.TS2322, fmt.Sprintf("Type '%s' is not assignable to type '%s'.",
							spreadElementType.String(), arrayType.ElementType.String()))
					}
				} else if spreadType != types.Any {
					// Spread of non-array type (error should be caught elsewhere)
					c.addError(elemNode, fmt.Sprintf("Type '%s' is not assignable to type '%s'",
						spreadType.String(), arrayType.ElementType.String()))
				}
			} else {
				// Regular element
				c.visitWithContext(elemNode, &ContextualType{
					ExpectedType: arrayType.ElementType,
					IsContextual: true,
					Asserted:     context.Asserted,
					OfParameter:  context.OfParameter,
				})

				// Validate that the element is assignable to the expected element type
				actualElemType := elemNode.GetComputedType()
				if actualElemType == nil {
					actualElemType = types.Any
				}

				if ownElements {
					fits = fits && c.rel.IsAssignable(actualElemType, arrayType.ElementType)
				} else if !c.assignableToFresh(elemNode, actualElemType, arrayType.ElementType) {
					c.reportNotAssignable(elemNode, elemNode, actualElemType, arrayType.ElementType, headAssign)
				}
			}
		}

		if !fits || (context.OfParameter || ofIterable) && len(node.Elements) > 0 {
			// An asserted literal keeps the type of its elements, for the
			// assertion to compare.
			var elems []types.Type
			for _, e := range node.Elements {
				t := e.GetComputedType()
				if _, isSpread := e.(*parser.SpreadElement); isSpread {
					t = c.getSpreadElementType(t)
				}
				elems = append(elems, c.widenKept(c.keepContextLiterals(t, arrayType.ElementType, 0)))
			}
			node.SetComputedType(&types.ArrayType{ElementType: types.NewUnionType(elems...)})
			return
		}

		// Use the expected array type as the result (even if there are errors)
		node.SetComputedType(arrayType)
		if checkerDebug {
			debugPrintf("// [Checker ArrayLitContext] Set type to expected array type: %s\n", arrayType.String())
		}
		return
	}

	if _, open := expectedType.(*types.TypeParameterType); open && context.OfParameter && len(node.Elements) == 0 && c.strictNullChecks {
		// In `[["a", []], ["b", ["x"]]]` the other lists say what is in it.
		node.SetComputedType(&types.ArrayType{ElementType: types.Never})
		return
	}

	// For other expected types, fall back to regular array literal checking
	debugPrintf("// [Checker ArrayLitContext] Expected type is not array or tuple (%T). Using regular array checking.\n", expectedType)
	c.checkArrayLiteral(node)
}

// tupleElementAt is the type of t's element at i, one of its rest included, or
// nil.
func tupleElementAt(t *types.TupleType, i int) types.Type {
	if i < len(t.ElementTypes) {
		return t.ElementTypes[i]
	}
	if arr, ok := t.RestElementType.(*types.ArrayType); ok {
		return arr.ElementType
	}
	return nil
}

// unionTupleMembers is the tuple types (readonly unwrapped) of a union
// context whose members other than null and undefined are all tuples, or nil.
func unionTupleMembers(t types.Type) []*types.TupleType {
	u, ok := t.(*types.UnionType)
	if !ok {
		return nil
	}
	var tuples []*types.TupleType
	for _, m := range u.Types {
		if m == types.Null || m == types.Undefined {
			continue
		}
		if ro, isRO := m.(*types.ReadonlyType); isRO {
			m = ro.InnerType
		}
		tt, isTuple := m.(*types.TupleType)
		if !isTuple {
			return nil
		}
		tuples = append(tuples, tt)
	}
	return tuples
}

// checkArrayLiteralInTupleUnion types an array literal whose context is a
// union of tuple types as a tuple, each element contextually typed by the
// union of the members' element types at its position (tsc's
// getContextualTypeForElementExpression over the union).
func (c *Checker) checkArrayLiteralInTupleUnion(node *parser.ArrayLiteral, tuples []*types.TupleType) {
	elemTypes := make([]types.Type, len(node.Elements))
	for i, elemNode := range node.Elements {
		var ctxParts []types.Type
		for _, tt := range tuples {
			switch {
			case i < len(tt.ElementTypes):
				ctxParts = append(ctxParts, tt.ElementTypes[i])
			case tt.RestElementType != nil:
				if arr, ok := tt.RestElementType.(*types.ArrayType); ok {
					ctxParts = append(ctxParts, arr.ElementType)
				} else {
					ctxParts = append(ctxParts, tt.RestElementType)
				}
			}
		}
		var ctx types.Type
		if len(ctxParts) > 0 {
			ctx = types.NewUnionType(ctxParts...)
			c.visitWithContext(elemNode, &ContextualType{ExpectedType: ctx, IsContextual: true})
		} else {
			c.visit(elemNode)
		}
		et := elemNode.GetComputedType()
		if et == nil {
			et = types.Any
		}
		if lit, ok := et.(*types.LiteralType); ok && !literalKeptByContext(lit, ctx) {
			et = c.widenElement(node.Elements[i], lit)
		}
		elemTypes[i] = et
	}
	node.SetComputedType(&types.TupleType{ElementTypes: elemTypes})
}

// soleArrayMember is the array type a union context names besides nullish
// and primitive members (readonly unwrapped), or nil.
func soleArrayMember(t types.Type) *types.ArrayType {
	u, ok := t.(*types.UnionType)
	if !ok {
		return nil
	}
	var found *types.ArrayType
	for _, m := range u.Types {
		if ro, isRO := m.(*types.ReadonlyType); isRO {
			m = ro.InnerType
		}
		switch mt := m.(type) {
		case *types.ArrayType:
			if found != nil {
				return nil
			}
			found = mt
		case *types.Primitive:
		default:
			if _, lit := m.(*types.LiteralType); !lit {
				return nil
			}
		}
	}
	return found
}

// arrayFitsAnotherMember reports whether a union an array literal is typed by
// has members besides picked that some array is assignable to.
func arrayFitsAnotherMember(u *types.UnionType, picked types.Type) bool {
	for _, m := range u.Types {
		switch m.(type) {
		case *types.Primitive:
			if m == types.NonPrimitive {
				return true
			}
		case *types.LiteralType:
		default:
			if m != picked {
				return true
			}
		}
	}
	return false
}

// checkObjectLiteralWithContext handles contextual typing for object literals
// This allows array literals in property values to be typed as tuples when expected
func (c *Checker) checkObjectLiteralWithContext(node *parser.ObjectLiteral, context *ContextualType) {
	defer c.checkSpreadOverrides(node)
	c.noteShorthandRefs(node)
	expectedType := context.ExpectedType
	if checkerDebug {
		debugPrintf("// [Checker ObjectLitContext] Expected type: %T (%s)\n", expectedType, expectedType.String())
	}

	// Try to get the expected type as an ObjectType
	var expectedObjType *types.ObjectType
	switch et := expectedType.(type) {
	case *types.ObjectType:
		expectedObjType = et
	case *types.MappedType:
		// Expand mapped type to ObjectType if possible
		expanded := c.expandMappedType(et)
		if objType, ok := expanded.(*types.ObjectType); ok {
			expectedObjType = objType
		}
	case *types.IntersectionType:
		expectedObjType, _ = c.structuralObject(et)
	}

	// If we couldn't get an ObjectType, fall back to regular checking
	if expectedObjType == nil {
		debugPrintf("// [Checker ObjectLitContext] Expected type is not an object type. Falling back to regular checking.\n")
		c.checkObjectLiteral(node)
		return
	}
	literalCtx := c.takeLiteralContext(node)
	methodThis := c.jsLiteralThis[node]
	if methodThis == nil {
		methodThis = c.literalThisType(literalCtx)
	}

	if checkerDebug {
		debugPrintf("// [Checker ObjectLitContext] Using object type with %d properties\n", len(expectedObjType.Props()))
	}

	// Process the object literal with contextual typing for property values
	fields := make(map[string]types.Type)
	spreadOptional := map[string]bool{}
	var names objectLiteralNames
	var generic genericSpreads
	spreadsAny := false // `{ ...anyValue }` is any

	for _, prop := range node.Properties {
		var keyName string

		switch key := prop.Key.(type) {
		case *parser.Identifier:
			keyName = key.Value
		case *parser.StringLiteral:
			keyName = key.Value
		case *parser.NumberLiteral:
			keyName = jsNumberKey(key.Value)
		case *parser.BigIntLiteral:
			keyName = key.Value
		case *parser.SpreadElement:
			// Handle spread - visit and merge properties
			c.visit(key.Argument)
			argType := key.Argument.GetComputedType()
			if argType == nil {
				argType = types.Any
			}
			widenedType := c.apparentType(c.rel.GetWidenedType(argType))
			if widenedType == types.Any {
				spreadsAny = true
			}
			if c.isGenericObject(argType, 0) && c.apparentType(argType) != types.Any {
				generic.add(prop, argType)
				continue
			}
			c.mergeSpreadOperand(fields, spreadOptional, widenedType)
			c.dropHyphenated(node, fields)
			continue
		case *parser.ComputedPropertyName:
			c.markContextualYield(key.Expr)
			c.visitComputedName(key.Expr)
			if literal, ok := key.Expr.(*parser.StringLiteral); ok {
				keyName = literal.Value
			} else if literal, ok := key.Expr.(*parser.NumberLiteral); ok {
				keyName = jsNumberKey(literal.Value)
			} else if symKey, ok := wellKnownSymbolKey(key.Expr); ok {
				keyName = symKey
			} else if name, ok := signedNumberKey(key.Expr); ok {
				keyName = name
			} else {
				keyName = "__COMPUTED_PROPERTY__"
			}
		default:
			keyName = "__UNKNOWN_KEY__"
		}

		delete(spreadOptional, keyName)

		// Check for duplicate keys
		isShorthand := false
		if keyIdent, keyOk := prop.Key.(*parser.Identifier); keyOk {
			if valIdent, valOk := prop.Value.(*parser.Identifier); valOk {
				isShorthand = (keyIdent == valIdent || keyIdent.Value == valIdent.Value)
			}
		}

		names.add(c, prop, keyName, isShorthand)

		// Visit the property value with context if we have an expected type for this property
		expectedPropType := expectedObjType.Props()[keyName]
		if expectedPropType == nil {
			expectedPropType = indexedMemberContext(expectedObjType, prop.Key)
		}
		uninferredPropType := expectedPropType
		expectedPropType = c.argumentContext(literalCtx.inference, prop.Value, expectedPropType)
		c.passLiteralContext(literalCtx, prop.Value)
		savedThis, savedMethod, savedFn := c.currentThisType, c.inObjectMethod, c.objectLiteralFunction
		if methodThis != nil && bindsOwnThis(prop.Value) {
			c.currentThisType, c.inObjectMethod, c.objectLiteralFunction = methodThis, true, prop.Value
		}
		if expectedPropType != nil {
			if checkerDebug {
				debugPrintf("// [Checker ObjectLitContext] Property '%s' has expected type: %s\n", keyName, expectedPropType.String())
			}
			c.visitWithContext(prop.Value, &ContextualType{
				ExpectedType: expectedPropType,
				IsContextual: true,
				Asserted:     context.Asserted,
				OfParameter:  context.OfParameter,
				Optional:     expectedObjType.IsPropertyOptional(keyName),
			})
		} else {
			// No expected type for this property - regular visit
			c.visit(prop.Value)
		}
		c.currentThisType, c.inObjectMethod, c.objectLiteralFunction = savedThis, savedMethod, savedFn

		valueType := prop.Value.GetComputedType()
		if valueType == nil {
			valueType = types.Any
		}
		// An accessor's property has the getter's return type, or else the
		// setter's parameter type.
		if literalMemberKind(prop)&kindAccessor != 0 {
			md := prop.Value.(*parser.MethodDefinition)
			fn, _ := valueType.(*types.ObjectType)
			if fn == nil || len(fn.CallSigs()) == 0 {
				valueType = types.Any
			} else if sig := fn.CallSigs()[0]; md.Kind == "getter" {
				valueType = sig.ReturnType
			} else if _, hasGetter := fields[keyName]; hasGetter {
				continue
			} else if len(sig.ParameterTypes) > 0 {
				valueType = sig.ParameterTypes[0]
			} else {
				valueType = types.Any
			}
			if valueType == nil {
				valueType = types.Any
			}
		}
		c.inferFromMember(literalCtx.inference, uninferredPropType, valueType)

		// Handle __proto__: value specially
		if keyName == "__proto__" && !isShorthand {
			widenedProtoType := c.rel.GetWidenedType(valueType)
			if protoObjType, ok := widenedProtoType.(*types.ObjectType); ok {
				for propName, propType := range protoObjType.Props() {
					if _, exists := fields[propName]; !exists {
						fields[propName] = propType
					}
				}
			}
		} else {
			fields[keyName] = valueType
		}
	}

	if spreadsAny {
		node.SetComputedType(types.Any)
		return
	}

	// Create the result type
	resultType := &types.ObjectType{Properties: fields, PropertyOrder: objectLiteralKeyOrder(node)}
	markObjectLiteral(resultType, node)
	c.keepRegularLiterals(node, resultType.Props())
	c.noteFlattenedSpread(node)
	for key := range spreadOptional {
		if resultType.OptionalProperties == nil {
			resultType.OptionalProperties = map[string]bool{}
		}
		resultType.OptionalProperties[key] = true
	}
	if len(generic.operands) > 0 {
		node.SetComputedType(c.withGenericSpreads(node, &generic, resultType))
		return
	}
	node.SetComputedType(resultType)
	if checkerDebug {
		debugPrintf("// [Checker ObjectLitContext] Result type: %s\n", resultType.String())
	}
}

// mergeSpreadOperand merges a spread operand's properties into fields,
// returning false if the type can't be spread at all. A union (typically
// the result of `cond && {...}`) distributes: each object member merges its
// properties, and a falsy/nullish member — the short-circuit branch of the
// `&&`/`||`/`??` that produced the union — contributes nothing, exactly as
// it would at runtime.
func (c *Checker) mergeSpreadOperand(fields map[string]types.Type, optional map[string]bool, t types.Type) bool {
	return c.mergeSpread(fields, optional, t, false)
}

// noteFlattenedSpread records an object literal checked while
// spreadFlattened was set, and clears the flag.
func (c *Checker) noteFlattenedSpread(t *parser.ObjectLiteral) {
	if !c.spreadFlattened {
		return
	}
	c.spreadFlattened = false
	if c.flattenedSpreads == nil {
		c.flattenedSpreads = map[parser.Node]bool{}
	}
	c.flattenedSpreads[t] = true
}

// mergeSpread merges a spread operand's properties into fields. A property
// the operand may lack (optional, or from an operand that may be null or
// undefined) stays optional and keeps the earlier property's type alongside
// its own (tsc's getSpreadType).
func (c *Checker) mergeSpread(fields map[string]types.Type, optional map[string]bool, t types.Type, mayLack bool) bool {
	switch spreadType := t.(type) {
	case *types.ObjectType:
		if checkerDebug {
			debugPrintf("// [Checker ObjectLit Spread] Merging properties from spread object: %s\n", spreadType.String())
		}
		for propName, propType := range spreadableProps(spreadType) {
			propType = types.SpreadMember(spreadType, propType)
			if !mayLack && !spreadType.IsPropertyOptional(propName) {
				fields[propName] = propType // Later properties override earlier ones
				delete(optional, propName)
				continue
			}
			if earlier, ok := fields[propName]; ok {
				fields[propName] = types.NewUnionType(earlier, propType)
			} else {
				fields[propName] = propType
				optional[propName] = true
			}
		}
		return true
	case *types.ArrayType:
		// Arrays can be spread but only add numeric indices and length.
		// For simplicity, we'll allow this but not add specific properties.
		debugPrintf("// [Checker ObjectLit Spread] Spreading array type (no properties added)\n")
		return true
	case *types.UnionType:
		// An operand that may be null or undefined spreads nothing then.
		nullable := mayLack
		objects := 0
		for _, member := range spreadType.Types {
			if member == types.Undefined || member == types.Null {
				nullable = true
			} else if _, isObj := member.(*types.ObjectType); isObj {
				objects++
			}
		}
		if objects > 1 {
			// FIXME: tsc distributes the spread over the union's members
			// ({ ...(A | B) } is { ...A } | { ...B }); this merges them.
			c.spreadFlattened = true
		}
		for _, member := range spreadType.Types {
			if !c.mergeSpread(fields, optional, member, nullable) {
				return false
			}
		}
		return true
	case *types.TypeParameterType:
		// Spreading a type parameter is allowed whatever its constraint
		// (#616); the constraint's known properties carry over when it has
		// object shape.
		if p := spreadType.Parameter; p != nil && p.Constraint != nil {
			c.mergeSpread(fields, optional, c.rel.GetWidenedType(p.Constraint), mayLack)
		}
		return true
	case *types.IntersectionType:
		// `T & { error: unknown }` (an `in`-narrowed type parameter) is
		// spreadable when every member is, and each contributes its
		// properties. FIXME: tsc keeps the spread of a generic intersection
		// generic; its members' properties are merged here instead.
		for _, member := range spreadType.Types {
			if !c.mergeSpread(fields, optional, c.apparentType(c.rel.GetWidenedType(member)), mayLack) {
				return false
			}
		}
		return true
	case *types.MappedType:
		if expanded, ok := c.structuralObject(spreadType); ok {
			return c.mergeSpread(fields, optional, expanded, mayLack)
		}
		return true // generic: spreadable, as a type parameter is
	case *types.IndexedAccessType, *types.ConditionalType:
		// A generic object type is spreadable; its base constraint's known
		// properties carry over.
		if base := c.baseConstraint(t, 0); base != nil && base != t {
			c.mergeSpread(fields, optional, c.apparentType(c.rel.GetWidenedType(base)), mayLack)
		}
		return true
	case *types.LiteralType:
		// A literal member of a union only ever shows up here as the falsy
		// branch a logical operator retained (e.g. `false` from `cnd && {}`);
		// it contributes no properties, same as spreading `undefined`.
		if !spreadType.Value.IsTruthy() {
			return true
		}
		return false
	default:
		// Allow undefined (from yield without argument), any (can't verify
		// statically), null and boolean (the other short-circuit results
		// `&&`/`||`/`??` can retain).
		// `object` (NonPrimitive) is spreadable too, with no known properties.
		if t == types.Any || t == types.Undefined || t == types.Null || t == types.Boolean || t == types.NonPrimitive {
			debugPrintf("// [Checker ObjectLit Spread] Spreading any/undefined/null/boolean type (no properties added)\n")
			return true
		}
		return false
	}
}

// spreadableProps returns the properties a spread or object rest copies
// from obj: its own spreadable members, and a class constructor's prototype.
func spreadableProps(obj *types.ObjectType) map[string]types.Type {
	props := make(map[string]types.Type)
	if obj.IsClassConstructor() {
		if pt, ok := obj.EffectiveProperty("prototype"); ok {
			props["prototype"] = pt
		} else if sigs := obj.ConstructSigs(); len(sigs) > 0 && sigs[0].ReturnType != nil {
			props["prototype"] = sigs[0].ReturnType
		}
	}
	all := obj.Props()
	// An interface's inherited members (`interface RequestInit extends
	// _RequestInit {}` with the base resolved lazily) are spread too.
	if len(obj.Bases()) > 0 {
		inherited := make(map[string]types.Type, len(all))
		for _, name := range obj.EffectivePropertyNames() {
			if t, ok := obj.EffectiveProperty(name); ok {
				inherited[name] = t
			}
		}
		all = inherited
	}
	for name, t := range all {
		if isSpreadableMember(obj, name) {
			// A set-only accessor reads as undefined.
			if obj.WriteOnlyProperties[name] {
				t = types.Undefined
			}
			props[name] = t
		}
	}
	return props
}

// annotatesParameter reports whether a setter writes the type it takes.
func annotatesParameter(setter *parser.FunctionLiteral) bool {
	return setter != nil && len(setter.Parameters) > 0 && setter.Parameters[0].TypeAnnotation != nil
}

// isSpreadableMember reports whether a spread copies a property: private
// names never are, nor are a class's methods and accessors, which live on
// the prototype (tsc's isSpreadableProperty).
func isSpreadableMember(obj *types.ObjectType, name string) bool {
	if strings.HasPrefix(name, "#") {
		return false
	}
	if info := obj.GetMemberAccessInfo(name); info != nil && (info.IsMethod || info.IsGetter || info.IsSetter) {
		return false
	}
	return true
}

// checkObjectLiteral checks the type of an object literal expression.
func (c *Checker) checkObjectLiteral(node *parser.ObjectLiteral) {
	defer c.checkSpreadOverrides(node)
	c.noteShorthandRefs(node)
	literalCtx := c.takeLiteralContext(node)
	fields := make(map[string]types.Type)
	var names objectLiteralNames
	getters, setters := map[string]bool{}, map[string]bool{} // the accessors, by name
	spreadsAny := false                                      // `{ ...anyValue }` is any, as in tsc
	var generic genericSpreads
	spreadOptional := map[string]bool{}

	// --- NEW: Create preliminary object type for 'this' context ---
	// We need to construct the object type first so function methods can reference it
	preliminaryObjType := &types.ObjectType{Properties: make(map[string]types.Type)}

	// First pass: collect all non-function properties AND create preliminary function signatures
	for _, prop := range node.Properties {
		var keyName string

		switch key := prop.Key.(type) {
		case *parser.Identifier:
			keyName = key.Value
		case *parser.StringLiteral:
			keyName = key.Value
		case *parser.NumberLiteral: // Allow number literals as keys, convert to string
			// Note: JavaScript converts number keys to strings internally
			keyName = jsNumberKey(key.Value) // Simple conversion
		case *parser.BigIntLiteral: // Allow bigint literals as keys, convert to string
			// Note: JavaScript converts bigint keys to strings internally
			keyName = key.Value // BigIntLiteral.Value is already a string
		case *parser.SpreadElement:
			// Handle spread syntax: {...obj}
			// Check that the argument is an object type
			c.visit(key.Argument)
			argType := key.Argument.GetComputedType()
			if argType == nil {
				argType = types.Any
			}

			// Check if the type can be spread (is an object type)
			widenedType := c.apparentType(c.rel.GetWidenedType(argType))
			if widenedType == types.Any {
				spreadsAny = true
			}
			if c.isGenericObject(argType, 0) && widenedType != types.Any {
				if !c.mergeSpreadOperand(map[string]types.Type{}, map[string]bool{}, widenedType) {
					c.addErrorWithCode(key, errors.TS2698, "Spread types may only be created from object types.")
				}
				generic.add(prop, argType)
				continue
			}
			if !c.mergeSpreadOperand(fields, spreadOptional, widenedType) {
				c.addErrorWithCode(key, errors.TS2698, "Spread types may only be created from object types.")
			}
			c.dropHyphenated(node, fields)
			// Skip the rest of the property processing for spread elements
			continue
		case *parser.ComputedPropertyName:
			// Handle computed properties: [expression]
			c.markContextualYield(key.Expr)
			c.visitComputedName(key.Expr)
			// TS2464: computed property name must be string, number, symbol, or any.
			c.validateComputedPropertyNameType(key.Expr, key)

			// Note: keyType is computed but primarily used for validation
			// The actual key name is determined at runtime for computed properties

			// Try to get a compile-time constant key if possible
			if literal, ok := key.Expr.(*parser.StringLiteral); ok {
				keyName = literal.Value
			} else if literal, ok := key.Expr.(*parser.NumberLiteral); ok {
				keyName = jsNumberKey(literal.Value)
			} else if literal, ok := key.Expr.(*parser.BigIntLiteral); ok {
				keyName = literal.Value
			} else if memberExpr, ok := key.Expr.(*parser.MemberExpression); ok {
				// Check for Symbol.iterator access
				if objectIdent, ok := memberExpr.Object.(*parser.Identifier); ok {
					if objectIdent.Value == "Symbol" {
						if propertyIdent, ok := memberExpr.Property.(*parser.Identifier); ok {
							if propertyIdent.Value == "iterator" {
								// This is Symbol.iterator - treat as computed symbol key (no stringization)
								keyName = "__COMPUTED_PROPERTY__"
							} else {
								// Other Symbol properties - use generic @@symbol: prefix
								keyName = "@@symbol:" + propertyIdent.Value
							}
						} else {
							// Complex Symbol property access
							keyName = "__COMPUTED_PROPERTY__"
						}
					} else {
						// Non-Symbol member expression
						keyName = "__COMPUTED_PROPERTY__"
					}
				} else {
					// Complex computed property expression - mark for index signature
					keyName = "__COMPUTED_PROPERTY__"
				}
			} else if name, ok := signedNumberKey(key.Expr); ok {
				keyName = name
			} else {
				// Complex computed property expression - mark for index signature
				keyName = "__COMPUTED_PROPERTY__"
			}
		default:
			// Unsupported key type
			c.addError(prop.Key, fmt.Sprintf("unsupported object literal key type: %T", prop.Key))
			keyName = "__UNKNOWN_KEY__"
		}

		delete(spreadOptional, keyName)

		// Detect if this is shorthand property syntax ({x} instead of {x: value})
		isShorthand := false
		if keyIdent, keyOk := prop.Key.(*parser.Identifier); keyOk {
			if valIdent, valOk := prop.Value.(*parser.Identifier); valOk {
				// Shorthand if same identifier (by reference) or same name
				isShorthand = (keyIdent == valIdent || keyIdent.Value == valIdent.Value)
			}
		}

		names.add(c, prop, keyName, isShorthand)

		// For non-function properties, visit and store the type immediately
		if _, isFunctionLiteral := prop.Value.(*parser.FunctionLiteral); !isFunctionLiteral {
			if _, isArrowFunction := prop.Value.(*parser.ArrowFunctionLiteral); !isArrowFunction {
				if _, isShorthandMethod := prop.Value.(*parser.ShorthandMethod); !isShorthandMethod {
					if _, isMethodDef := prop.Value.(*parser.MethodDefinition); !isMethodDef {
						// Visit the value to determine its type
						c.passLiteralContext(literalCtx, prop.Value)
						c.visit(prop.Value)
						valueType := prop.Value.GetComputedType()
						if valueType == nil {
							// If visiting the value failed, checker should have added error.
							// Default to Any to prevent cascading nil errors.
							valueType = types.Any
						}

						// Special handling for __proto__: only colon syntax sets prototype
						// Per Annex B.3.1, shorthand {__proto__} creates a regular own property
						// (isShorthand was detected earlier in the loop)
						if keyName == "__proto__" && !isShorthand {
							// __proto__: value sets the prototype, so merge its properties into the object type
							widenedProtoType := c.rel.GetWidenedType(valueType)
							if protoObjType, ok := widenedProtoType.(*types.ObjectType); ok {
								// Merge prototype properties into our object
								for propName, propType := range protoObjType.Props() {
									// Only add if not already defined (own properties override prototype)
									if _, exists := fields[propName]; !exists {
										fields[propName] = propType
										preliminaryObjType.SetProperty(propName, propType)
									}
								}
							}
							// Don't add __proto__ itself as a property
						} else {
							fields[keyName] = valueType
							thisMember := valueType
							switch t := valueType.(type) { // what a method may assign to it
							case *types.UnionType:
								thisMember = c.rel.WidenFreshMembers(t)
							case *types.EnumMemberType:
								thisMember = types.WidenEnumMember(t)
							}
							preliminaryObjType.SetProperty(keyName, thisMember)
						}
					}
				}
			}
		}
	}

	// Second pass: create preliminary function signatures for all function properties
	for _, prop := range node.Properties {
		var keyName string

		switch key := prop.Key.(type) {
		case *parser.Identifier:
			keyName = key.Value
		case *parser.StringLiteral:
			keyName = key.Value
		case *parser.NumberLiteral:
			keyName = jsNumberKey(key.Value)
		case *parser.BigIntLiteral:
			keyName = key.Value
		case *parser.SpreadElement:
			continue // Skip spread elements
		case *parser.ComputedPropertyName:
			// Handle computed properties in the same way as first pass
			if literal, ok := key.Expr.(*parser.StringLiteral); ok {
				keyName = literal.Value
			} else if literal, ok := key.Expr.(*parser.NumberLiteral); ok {
				keyName = jsNumberKey(literal.Value)
			} else if literal, ok := key.Expr.(*parser.BigIntLiteral); ok {
				keyName = literal.Value
			} else if memberExpr, ok := key.Expr.(*parser.MemberExpression); ok {
				// Check for Symbol.iterator access
				if objectIdent, ok := memberExpr.Object.(*parser.Identifier); ok {
					if objectIdent.Value == "Symbol" {
						if propertyIdent, ok := memberExpr.Property.(*parser.Identifier); ok {
							if propertyIdent.Value == "iterator" {
								// This is Symbol.iterator - treat as computed symbol key
								keyName = "__COMPUTED_PROPERTY__"
							} else {
								// Other Symbol properties - use generic @@symbol: prefix
								keyName = "@@symbol:" + propertyIdent.Value
							}
						} else {
							// Complex Symbol property access
							keyName = "__COMPUTED_PROPERTY__"
						}
					} else {
						// Non-Symbol member expression
						keyName = "__COMPUTED_PROPERTY__"
					}
				} else {
					// Complex computed property expression - mark for index signature
					keyName = "__COMPUTED_PROPERTY__"
				}
			} else if name, ok := signedNumberKey(key.Expr); ok {
				keyName = name
			} else {
				// Complex computed property expression - mark for index signature
				keyName = "__COMPUTED_PROPERTY__"
			}
		default:
			// Unsupported key type
			c.addError(prop.Key, fmt.Sprintf("unsupported object literal key type: %T", prop.Key))
			keyName = "__UNKNOWN_KEY__"
		}

		// Skip if already processed in first pass
		if _, alreadyProcessed := fields[keyName]; alreadyProcessed {
			continue
		}

		// Create preliminary function signatures for function properties
		if funcLit, isFunctionLiteral := prop.Value.(*parser.FunctionLiteral); isFunctionLiteral {
			preliminaryFuncSig := c.resolveFunctionLiteralSignature(funcLit, c.env, false)
			if preliminaryFuncSig == nil {
				preliminaryFuncSig = &types.Signature{
					ParameterTypes: make([]types.Type, len(funcLit.Parameters)),
					ReturnType:     types.Any,
				}
				for i := range preliminaryFuncSig.ParameterTypes {
					preliminaryFuncSig.ParameterTypes[i] = types.Any
				}
			}
			preliminaryObjType.SetProperty(keyName, types.NewFunctionType(preliminaryFuncSig))
		} else if _, isArrowFunction := prop.Value.(*parser.ArrowFunctionLiteral); isArrowFunction {
			// For arrow functions, we can use a generic function type temporarily
			preliminaryObjType.SetProperty(keyName, types.NewFunctionType(&types.Signature{
				ParameterTypes: []types.Type{}, // We'll refine this later
				ReturnType:     types.Any,
			}))
		} else if shorthandMethod, isShorthandMethod := prop.Value.(*parser.ShorthandMethod); isShorthandMethod {
			// Create preliminary function signature for shorthand methods
			paramTypes := make([]types.Type, len(shorthandMethod.Parameters))
			scope := c.functionSignatureScope(c.env, shorthandMethod.Parameters, nil, shorthandMethod.ReturnTypeAnnotation)
			defaults := c.newDefaultScope(c.env, shorthandMethod.Parameters, false)
			for i, param := range shorthandMethod.Parameters {
				if param.TypeAnnotation != nil {
					paramTypes[i] = scope.resolve(param.TypeAnnotation)
					scope.defineParam(param, paramTypes[i])
				} else if defaultedParameter(param) {
					paramTypes[i] = defaults.typeOf(param)
				}
				if paramTypes[i] == nil {
					paramTypes[i] = types.Any
				}
				defaults.define(param, paramTypes[i])
			}

			var returnType types.Type
			if shorthandMethod.ReturnTypeAnnotation != nil {
				returnType = scope.resolve(shorthandMethod.ReturnTypeAnnotation)
			}
			if returnType == nil {
				returnType = types.Any // We'll infer this later during body checking
			}

			preliminaryFuncSig := &types.Signature{
				ParameterTypes: paramTypes,
				ReturnType:     returnType,
			}
			preliminaryObjType.SetProperty(keyName, types.NewFunctionType(preliminaryFuncSig))
		} else if methodDef, isMethodDef := prop.Value.(*parser.MethodDefinition); isMethodDef {
			// Create preliminary function signature for method definitions (getters/setters)
			if methodDef.Value != nil {
				funcLit := methodDef.Value // Already a *parser.FunctionLiteral
				preliminaryFuncSig := c.resolveFunctionLiteralSignature(funcLit, c.env, false)
				if preliminaryFuncSig == nil {
					preliminaryFuncSig = &types.Signature{
						ParameterTypes: make([]types.Type, len(funcLit.Parameters)),
						ReturnType:     types.Any,
					}
					for i := range preliminaryFuncSig.ParameterTypes {
						preliminaryFuncSig.ParameterTypes[i] = types.Any
					}
				}

				if methodDef.Kind == "getter" {
					preliminaryObjType.SetProperty(keyName, preliminaryFuncSig.ReturnType)
				} else if methodDef.Kind == "setter" {
					if len(preliminaryFuncSig.ParameterTypes) > 0 {
						preliminaryObjType.SetProperty(keyName, preliminaryFuncSig.ParameterTypes[0])
					} else {
						preliminaryObjType.SetProperty(keyName, types.Any)
					}
				} else {
					preliminaryObjType.SetProperty(keyName, types.NewFunctionType(preliminaryFuncSig))
				}
			}
		}
	}

	// Third pass: visit function properties with 'this' context set to the complete preliminary type
	outerThisType := c.currentThisType      // Save outer this context
	outerInObjectMethod := c.inObjectMethod // Save outer object method context
	var litThis types.Type = preliminaryObjType
	if t := c.jsLiteralThis[node]; t != nil {
		litThis = t
	} else if t := c.literalThisType(literalCtx); t != nil {
		litThis = t
	}
	c.currentThisType = litThis // Set this context to the object being constructed
	c.inObjectMethod = true     // Mark that we're in an object method (for super support)
	if checkerDebug {
		debugPrintf("// [Checker ObjectLit] Set this context to: %s\n", preliminaryObjType.String())
	}

	for _, prop := range node.Properties {
		var keyName string

		switch key := prop.Key.(type) {
		case *parser.Identifier:
			keyName = key.Value
		case *parser.StringLiteral:
			keyName = key.Value
		case *parser.NumberLiteral:
			keyName = jsNumberKey(key.Value)
		case *parser.SpreadElement:
			continue // Skip spread elements
		case *parser.ComputedPropertyName:
			// Handle computed properties in the same way as previous passes
			if literal, ok := key.Expr.(*parser.StringLiteral); ok {
				keyName = literal.Value
			} else if literal, ok := key.Expr.(*parser.NumberLiteral); ok {
				keyName = jsNumberKey(literal.Value)
			} else if memberExpr, ok := key.Expr.(*parser.MemberExpression); ok {
				// Check for Symbol.iterator access
				if objectIdent, ok := memberExpr.Object.(*parser.Identifier); ok {
					if objectIdent.Value == "Symbol" {
						if propertyIdent, ok := memberExpr.Property.(*parser.Identifier); ok {
							if propertyIdent.Value == "iterator" {
								// This is Symbol.iterator - treat as computed symbol key
								keyName = "__COMPUTED_PROPERTY__"
							} else {
								// Other Symbol properties - use generic @@symbol: prefix
								keyName = "@@symbol:" + propertyIdent.Value
							}
						} else {
							// Complex Symbol property access
							keyName = "__COMPUTED_PROPERTY__"
						}
					} else {
						// Non-Symbol member expression
						keyName = "__COMPUTED_PROPERTY__"
					}
				} else {
					// Complex computed property expression - mark for index signature
					keyName = "__COMPUTED_PROPERTY__"
				}
			} else if name, ok := signedNumberKey(key.Expr); ok {
				keyName = name
			} else {
				// Complex computed property expression - mark for index signature
				keyName = "__COMPUTED_PROPERTY__"
			}
		default:
			// Unsupported key type
			keyName = "__UNKNOWN_KEY__"
		}

		// Skip if already processed in first pass (non-function properties).
		// An accessor's pair shares its key, so accessors are never skipped.
		// (Computed-key accessors are fully handled by the first pass.)
		isAccessor := false
		if md, ok := prop.Value.(*parser.MethodDefinition); ok && (md.Kind == "getter" || md.Kind == "setter") {
			_, computedKey := prop.Key.(*parser.ComputedPropertyName)
			isAccessor = !computedKey
		}
		if _, isNonFunction := fields[keyName]; isNonFunction && !isAccessor {
			continue
		}

		// Visit function properties with 'this' context
		if _, isFunctionLiteral := prop.Value.(*parser.FunctionLiteral); isFunctionLiteral {
			debugPrintf("// [Checker ObjectLit] Visiting function property '%s' with this context\n", keyName)
			outerFn := c.objectLiteralFunction
			c.objectLiteralFunction = prop.Value
			c.visit(prop.Value)
			c.objectLiteralFunction = outerFn
			valueType := prop.Value.GetComputedType()
			if valueType == nil {
				valueType = types.Any
			}
			fields[keyName] = valueType
		} else if _, isArrowFunction := prop.Value.(*parser.ArrowFunctionLiteral); isArrowFunction {
			// Arrow functions capture 'this' lexically from enclosing scope, NOT from object literal
			// Temporarily restore outer this type so arrow functions see the class/function 'this'
			debugPrintf("// [Checker ObjectLit] Visiting arrow function property '%s' with outer this context\n", keyName)
			c.currentThisType = outerThisType
			c.visit(prop.Value)
			c.currentThisType = litThis
			valueType := prop.Value.GetComputedType()
			if valueType == nil {
				valueType = types.Any
			}
			fields[keyName] = valueType
		} else if _, isShorthandMethod := prop.Value.(*parser.ShorthandMethod); isShorthandMethod {
			// Shorthand methods bind 'this' like regular function methods
			debugPrintf("// [Checker ObjectLit] Visiting shorthand method '%s' with this context\n", keyName)
			c.visit(prop.Value)
			valueType := prop.Value.GetComputedType()
			if valueType == nil {
				valueType = types.Any
			}
			fields[keyName] = valueType
		} else if methodDef, isMethodDef := prop.Value.(*parser.MethodDefinition); isMethodDef {
			// Handle getter/setter methods
			debugPrintf("// [Checker ObjectLit] Visiting method definition '%s' (kind: %s) with this context\n", keyName, methodDef.Kind)
			if methodDef.Kind == "setter" && methodDef.Value != nil {
				c.markParametersContextual(methodDef.Value.Parameters, nil) // typed by the getter
			}
			if methodDef.Kind == "getter" {
				if late := c.lateGetter(methodDef, litThis); late != nil {
					getters[keyName] = true
					fields[keyName] = late
					preliminaryObjType.SetProperty(keyName, late)
					continue
				}
			}
			c.visit(prop.Value)
			valueType := prop.Value.GetComputedType()
			if valueType == nil {
				valueType = types.Any
			}

			if methodDef.Kind == "getter" {
				// Check that getter has a return statement (TS2378)
				if methodDef.Value != nil && methodDef.Value.Body != nil && !bodyContainsReturn(methodDef.Value.Body) && c.endReachable(methodDef.Value.Body) {
					c.addErrorWithCode(methodDef.Key, errors.TS2378, "A 'get' accessor must return a value.")
				}
				getters[keyName] = true
				if objType, ok := valueType.(*types.ObjectType); ok && objType.IsCallable() && len(objType.CallSigs()) > 0 {
					fields[keyName] = objType.CallSigs()[0].ReturnType // Property type for type checker
				} else {
					fields[keyName] = types.Any
				}
			} else if methodDef.Kind == "setter" {
				setters[keyName] = true
				if getters[keyName] && !annotatesParameter(methodDef.Value) {
					// Its parameter has the type the getter returns.
				} else if objType, ok := valueType.(*types.ObjectType); ok && objType.IsCallable() && len(objType.CallSigs()) > 0 && len(objType.CallSigs()[0].ParameterTypes) > 0 {
					fields[keyName] = objType.CallSigs()[0].ParameterTypes[0] // Property type for type checker
				} else {
					fields[keyName] = types.Any
				}
			} else {
				// Regular method
				fields[keyName] = valueType
				debugPrintf("// [Checker ObjectLit] Stored method definition as '%s'\n", keyName)
			}
		}
	}

	if slices.ContainsFunc(node.Properties, func(p *parser.ObjectProperty) bool { _, spread := p.Key.(*parser.SpreadElement); return spread }) {
		c.readBySpread(fields)
	}

	// Restore outer this context
	c.currentThisType = outerThisType
	c.inObjectMethod = outerInObjectMethod
	debugPrintf("// [Checker ObjectLit] Restored this context to: %v\n", outerThisType)

	// Handle dynamic computed properties by creating index signatures.
	computedValueTypes := collectDynamicComputedObjectValueTypes(node)
	hasComputedProperties := len(computedValueTypes) > 0
	finalFields := make(map[string]types.Type)

	for key, valueType := range fields {
		if key == "__COMPUTED_PROPERTY__" {
			// Special-case: if the computed key expression was Symbol.iterator, record an explicit property marker
			// so iterable detection can succeed.
			finalFields["__COMPUTED_PROPERTY__"] = unionTypesOrAny(computedValueTypes, valueType)
		} else {
			finalFields[key] = valueType
		}
	}

	// Create the final ObjectType
	objType := &types.ObjectType{Properties: finalFields, PropertyOrder: objectLiteralKeyOrder(node)}
	c.noteFlattenedSpread(node)
	for key := range spreadOptional {
		if _, ok := finalFields[key]; ok {
			if objType.OptionalProperties == nil {
				objType.OptionalProperties = map[string]bool{}
			}
			objType.OptionalProperties[key] = true
		}
	}
	// A getter without a setter is a read-only property.
	for name := range getters {
		if !setters[name] {
			setReadonlyProperty(objType, name, true)
		}
	}
	for name := range setters {
		if !getters[name] {
			if objType.WriteOnlyProperties == nil {
				objType.WriteOnlyProperties = map[string]bool{}
			}
			objType.WriteOnlyProperties[name] = true
		}
	}

	// If we have computed properties, add an index signature
	if hasComputedProperties {
		// Create union of all computed value types
		var indexValueType types.Type
		if len(computedValueTypes) == 1 {
			indexValueType = computedValueTypes[0]
		} else if len(computedValueTypes) > 1 {
			indexValueType = types.NewUnionType(computedValueTypes...)
		} else {
			indexValueType = types.Any
		}

		// Add string index signature
		objType.Materialize()
		objType.IndexSignatures = []*types.IndexSignature{
			{
				KeyType:   types.String,
				ValueType: indexValueType,
			},
		}
		if c.onlySymbolKeys(node) {
			objType.IndexSignatures = append(objType.IndexSignatures, &types.IndexSignature{
				KeyType: types.Symbol, ValueType: indexValueType, Synthetic: true,
			})
		}
	}

	if spreadsAny {
		node.SetComputedType(types.Any)
		return
	}

	if len(generic.operands) > 0 {
		node.SetComputedType(c.withGenericSpreads(node, &generic, objType))
		return
	}

	// Set the computed type for the ObjectLiteral node itself
	if c.jsSource {
		objType.JSLiteral = true
	}
	for _, prop := range node.Properties {
		if key, isString := prop.Key.(*parser.StringLiteral); isString {
			objType.NoteStringKey(key.Value)
		}
	}
	markObjectLiteral(objType, node)
	c.keepRegularLiterals(node, objType.Props())
	node.SetComputedType(objType)
	if checkerDebug {
		debugPrintf("// [Checker ObjectLit] Computed type: %s\n", objType.String())
	}
	debugPrintf("// [Checker ObjectLit] Has computed properties: %v, final fields: %v\n", hasComputedProperties, finalFields)
}

func collectDynamicComputedObjectValueTypes(node *parser.ObjectLiteral) []types.Type {
	var valueTypes []types.Type
	for _, prop := range node.Properties {
		if prop == nil || prop.Value == nil {
			continue
		}
		key, ok := prop.Key.(*parser.ComputedPropertyName)
		if !ok || !isDynamicComputedObjectKey(key) {
			continue
		}
		valueType := prop.Value.GetComputedType()
		if valueType == nil {
			valueType = types.Any
		}
		valueTypes = append(valueTypes, valueType)
	}
	return valueTypes
}

// onlySymbolKeys reports whether every dynamic computed key of node is a symbol.
func (c *Checker) onlySymbolKeys(node *parser.ObjectLiteral) bool {
	for _, prop := range node.Properties {
		if prop == nil {
			continue
		}
		key, ok := prop.Key.(*parser.ComputedPropertyName)
		if ok && isDynamicComputedObjectKey(key) && c.rel.GetWidenedType(key.Expr.GetComputedType()) != types.Symbol {
			return false
		}
	}
	return true
}

func isDynamicComputedObjectKey(key *parser.ComputedPropertyName) bool {
	switch expr := key.Expr.(type) {
	case *parser.StringLiteral, *parser.NumberLiteral, *parser.BigIntLiteral:
		return false
	case *parser.PrefixExpression:
		if _, signed := signedNumberKey(expr); signed {
			return false
		}
	case *parser.MemberExpression:
		// A well-known symbol other than Symbol.iterator names a member
		// (@@symbol:name); Symbol.iterator keeps the legacy marker key, which
		// collects the dynamic keys' values.
		if key, ok := wellKnownSymbolKey(expr); ok && key != "__COMPUTED_PROPERTY__" {
			return false
		}
	}
	return true
}

func unionTypesOrAny(typeList []types.Type, fallback types.Type) types.Type {
	if len(typeList) == 0 {
		if fallback != nil {
			return fallback
		}
		return types.Any
	}
	if len(typeList) == 1 {
		return typeList[0]
	}
	return types.NewUnionType(typeList...)
}

// --- NEW: Template Literal Check ---
func (c *Checker) checkTemplateLiteral(node *parser.TemplateLiteral) {
	// Template literals always evaluate to string type, regardless of interpolated expressions
	// But we still need to visit all the parts to check for type errors

	for _, part := range node.Parts {
		switch p := part.(type) {
		case *parser.TemplateStringPart:
			// String parts don't need type checking - they're always strings
			// TemplateStringPart doesn't implement Expression interface, so no SetComputedType
			debugPrintf("// [Checker TemplateLit] Processing string part: '%s'\n", p.Value)

		default:
			// Expression parts: visit them to check for type errors
			c.visit(part)
			// Get the computed type (cast to Expression interface for safety)
			if expr, ok := part.(parser.Expression); ok {
				exprType := expr.GetComputedType()
				if exprType == nil {
					exprType = types.Any // Handle potential error
				}

				// In JavaScript/TypeScript, any expression in template literal interpolation
				// gets converted to string, so we don't need to enforce any particular type.
				// However, we can warn about problematic types if needed in the future.
				if checkerDebug {
					debugPrintf("// [Checker TemplateLit] Interpolated expression type: %s\n", exprType.String())
				}
			} else {
				debugPrintf("// [Checker TemplateLit] WARNING: Non-expression part in template literal: %T\n", part)
			}
		}
	}

	// A template without substitutions, or with constant ones, is a string literal (`abc` has type "abc",
	// widening to string in a mutable location); otherwise the type is string.
	text, ok := noSubstitutionTemplateText(node)
	if !ok {
		text, ok = c.constantTemplate(node)
	}
	if ok {
		node.SetComputedType(&types.LiteralType{Value: vm.String(text)})
		return
	}
	node.SetComputedType(types.String)
	debugPrintf("// [Checker TemplateLit] Set template literal type to: string\n")
}

// checkTaggedTemplateExpression: the result type is any (string) for now; proper semantics later
func (c *Checker) checkTaggedTemplateExpression(node *parser.TaggedTemplateExpression) {
	// A tagged template is a call of the tag with the strings array and the
	// substitutions as arguments.
	strs := &parser.TypedPlaceholder{Token: node.Token}
	strsType := types.Type(types.Any)
	if t, ok := c.env.ResolveType("TemplateStringsArray"); ok && t != nil {
		strsType = t
	}
	strs.SetComputedType(strsType)
	args := []parser.Expression{strs}
	if node.Template != nil {
		for _, part := range node.Template.Parts {
			if e, ok := part.(parser.Expression); ok {
				if _, isStr := part.(*parser.TemplateStringPart); !isStr {
					args = append(args, e)
				}
			}
		}
	}
	call := &parser.CallExpression{Token: node.Token, Function: node.Tag, TypeArguments: node.TypeArguments, Arguments: args}
	c.visit(call)
	result := call.GetComputedType()
	if result == nil {
		result = types.Any
	}
	node.SetComputedType(result)
}

// Helper function
// instantiateAliasReference instantiates a generic type alias reference
// (`DeepReadonly<{ size: number }>`) through the checker's name-based
// substitution, which covers mapped, conditional and indexed-access bodies.
// nil if the alias isn't a known generic type.
func (c *Checker) instantiateAliasReference(ref *types.GenericTypeAliasForwardReference) types.Type {
	// A recursive alias (deoptional<T> = T extends ZodOptional<infer U> ?
	// deoptional<U> : T) re-enters here through its own body; past a depth
	// tsc would also give up on (TS2589), leave the reference unexpanded.
	if c.aliasInstantiationDepth >= maxAliasInstantiationDepth {
		return nil
	}
	resolved, found := c.env.ResolveType(ref.AliasName)
	if ref.Scope != nil {
		// Where the reference was written wins: the same name may mean
		// something else, or nothing, here.
		if t, ok := ref.Scope(ref.AliasName); ok {
			resolved, found = t, true
		}
	}
	// Instantiations are cached per generic and argument list: settleType and
	// conditional evaluation ask for the same references many times.
	var key aliasInstKey
	if generic, ok := resolved.(*types.GenericType); ok && found {
		key = aliasInstKey{generic: generic, args: typeListKey(ref.TypeArguments)}
		if cached, hit := c.aliasInstCache[key]; hit {
			return cached
		}
	}
	if c.aliasInstantiationDepth > 0 && c.aliasConditionWaits(ref, 0) {
		// Part of an alias being expanded, and not decidable yet: it stays a
		// reference, to be expanded when what it waits for is known.
		return nil
	}
	c.aliasInstantiationDepth++
	defer func() { c.aliasInstantiationDepth-- }()
	result := c.instantiateAliasReferenceUncached(ref, resolved, found)
	if key.generic != nil && len(c.instCache.awaiting) == 0 {
		if c.aliasInstCache == nil {
			c.aliasInstCache = map[aliasInstKey]types.Type{}
		}
		c.aliasInstCache[key] = result
	}
	return result
}

type aliasInstKey struct {
	generic *types.GenericType
	args    string
}

// typeListKey identifies an argument list by the identity of its types.
func typeListKey(ts []types.Type) string {
	var b strings.Builder
	for _, t := range ts {
		writeTypeKey(&b, t, 0)
		b.WriteByte(';')
	}
	return b.String()
}

// writeTypeKey writes a key equal for types known to be the same: each
// reference to T, each `"a"` written and each Set<string> resolved or
// substituted is a new object, keyed by what it is rather than where.
// Anything else is keyed by identity.
func writeTypeKey(b *strings.Builder, t types.Type, depth int) {
	if depth > 4 {
		fmt.Fprintf(b, "%p", t)
		return
	}
	switch tt := t.(type) {
	case *types.TypeParameterType:
		fmt.Fprintf(b, "%p|tp", tt.Parameter)
	case *types.LiteralType:
		b.WriteString(tt.String())
		b.WriteString("|lit")
	case *types.ArrayType:
		writeTypeKey(b, tt.ElementType, depth+1)
		b.WriteString("[]")
	case *types.UnionType:
		b.WriteString("(|")
		for _, m := range tt.Types {
			writeTypeKey(b, m, depth+1)
			b.WriteByte('|')
		}
		b.WriteByte(')')
	case *types.ObjectType:
		if g := tt.Instantiates; g != nil && !tt.Pending && len(tt.GenericArgs) == len(g.TypeParameters) {
			fmt.Fprintf(b, "%p<", g)
			for _, a := range tt.GenericArgs {
				writeTypeKey(b, a, depth+1)
				b.WriteByte(',')
			}
			b.WriteByte('>')
			return
		}
		fmt.Fprintf(b, "%p", t)
	default:
		fmt.Fprintf(b, "%p|%T", t, t)
	}
}

func (c *Checker) instantiateAliasReferenceUncached(ref *types.GenericTypeAliasForwardReference, resolved types.Type, found bool) types.Type {
	if !found {
		return c.awaitedReference(ref)
	}
	generic, ok := resolved.(*types.GenericType)
	if !ok && ref.Scope != nil && len(ref.TypeArguments) == 0 {
		return declaredReference(resolved)
	}
	if !ok || len(ref.TypeArguments) > len(generic.TypeParameters) {
		return nil
	}
	// Missing trailing arguments take their defaults (a bare forward
	// reference has none at all).
	for _, param := range generic.TypeParameters[len(ref.TypeArguments):] {
		if param.Default == nil {
			return nil
		}
	}
	for _, arg := range ref.TypeArguments {
		if arg == nil {
			return nil // a placeholder reference with no recorded arguments
		}
	}
	inst := c.instantiateGenericType(generic, ref.TypeArguments, nil)
	if inst == nil || inst == types.Type(ref) {
		return nil
	}
	return inst
}

// declaredReference is what a reference to a type that takes no arguments, made
// before its module in an import cycle declared it, stands for: resolved, what
// the module's scope says of the name, or nil if it is still not declared.
func declaredReference(resolved types.Type) types.Type {
	switch tt := resolved.(type) {
	case nil, *types.TypeAliasForwardReference, *types.GenericTypeAliasForwardReference:
		return nil
	case *types.ObjectType:
		if tt.Pending {
			return nil
		}
	}
	if resolved == types.Any {
		return nil
	}
	return resolved
}

// narrowedMember is the type guards and assignments leave the reference
// `a.b`, or nil if none did.
func (c *Checker) narrowedMember(node *parser.MemberExpression) types.Type {
	key := expressionToNarrowingKey(node)
	if key == "" {
		return nil
	}
	for env := c.env; env != nil; env = env.outer {
		if narrowed, exists := env.narrowings[key]; exists {
			return narrowed
		}
		if excluded, exists := env.narrowings[key+"__complement"]; exists {
			if narrowed := c.memberTypeWithout(node, excluded); narrowed != nil {
				return narrowed
			}
		}
	}
	return nil
}

func (c *Checker) checkMemberExpression(node *parser.MemberExpression) {
	if prop, ok := node.Property.(*parser.Identifier); ok && prop.Value == "" {
		// `obj.` with the name missing (TS1003 from the parser): tsc checks
		// the object but reports nothing for the empty name, and the access
		// has the error type.
		c.visit(node.Object)
		node.SetComputedType(types.Any)
		return
	}
	if len(c.expandoNames) > 0 {
		c.declareExpandoRead(node)
	}
	if prop, ok := node.Property.(*parser.Identifier); ok && c.checkGlobalThisMember(node.Object, prop.Value, node.Property) {
		node.SetComputedType(types.Any)
		return
	}
	if narrowed := c.narrowedMember(node); narrowed != nil {
		node.SetComputedType(narrowed)
		return
	}

	// 1. Visit the object part
	reportsBefore := c.reports
	c.visit(node.Object)
	objectType := node.Object.GetComputedType()
	if objectType == nil {
		// If visiting the object failed, checker should have added error.
		// Set objectType to Any to prevent cascading nil errors here.
		objectType = types.Any
	}

	// 2. Get the property name (Property can be Identifier or ComputedPropertyName)
	propertyName := c.extractPropertyName(node.Property)

	// 3. Widen the object type for checks
	widenedObjectType := c.rel.GetWidenedType(objectType)
	if arr, ok := widenedObjectType.(*types.ArrayType); ok && arr.ElementType == types.Unknown && c.strictNullChecks {
		if lit, ok := node.Object.(*parser.ArrayLiteral); ok && len(lit.Elements) == 0 {
			widenedObjectType = &types.ArrayType{ElementType: types.Never}
			node.Object.SetComputedType(widenedObjectType)
		}
	}
	widenedObjectType = c.openMembers(widenedObjectType)
	if ia, ok := widenedObjectType.(*types.IndexedAccessType); ok && propertyName != "" {
		// T[K] with T unconstrained can be anything, null included.
		c.reportPropertyNotFound(node.Property, node.Object, propertyName, ia.String())
		node.SetComputedType(types.Any)
		return
	}
	// Reading through `readonly T` is reading T. Unwrap it unless the inner
	// type is one the ReadonlyType case below handles itself (objects, and
	// arrays/tuples, whose mutators readonly hides): a type parameter or
	// mapped type underneath used to be rejected outright (#613).
	for {
		if ref, ok := widenedObjectType.(*types.GenericTypeAliasForwardReference); ok {
			// A recursive generic alias (`DeepReadonly<T[K]>`) left as a
			// forward reference: resolve it now that its arguments are known.
			if resolved := c.instantiateAliasReference(ref); resolved != nil {
				widenedObjectType = c.rel.GetWidenedType(resolved)
				continue
			}
			break
		}
		ro, ok := widenedObjectType.(*types.ReadonlyType)
		if !ok {
			break
		}
		switch ro.InnerType.(type) {
		case *types.ObjectType:
		case *types.ArrayType, *types.TupleType:
			// `readonly T[]` reads like `T[]` minus the mutators (#637).
			if c.onlyMutableArraysHave(propertyName) {
				c.reportPropertyNotFound(node.Property, node.Object, propertyName, ro.String())
				node.SetComputedType(types.Any) // already reported; don't cascade
				return
			}
			if member := c.globalEnvironment().declaredArrayMember("ReadonlyArray", propertyName); member != nil {
				node.SetComputedType(c.instantiateGenericMethod(member, arrayElement(ro.InnerType)))
				return
			}
			widenedObjectType = ro.InnerType
			continue
		default:
			widenedObjectType = c.rel.GetWidenedType(ro.InnerType)
			continue
		}
		break
	}
	if union, ok := widenedObjectType.(*types.UnionType); ok && slices.ContainsFunc(union.Types, isMappedType) {
		// Partial<A | B> is Partial<A> | Partial<B>: read each as an object.
		widenedObjectType = c.expandIfMappedType(union)
	}
	// An enum member reads the members of its value's primitive.
	if em, ok := widenedObjectType.(*types.EnumMemberType); ok {
		if _, isStr := em.Value.(string); isStr {
			widenedObjectType = types.String
		} else {
			widenedObjectType = types.Number
		}
	}

	switch widenedObjectType.(type) {
	case *types.ConditionalType, *types.IndexedAccessType, *types.KeyofType, *types.IntersectionType:
		// A path or key computed from a type parameter: `PathOf<T>`,
		// `keyof T & string`.
		if c.onlyStrings(widenedObjectType, 0) {
			widenedObjectType = types.String
		}
	}

	if tp, ok := objectType.(*types.TypeParameterType); ok {
		// The members of a type parameter's constraint, whose `this` is the
		// type parameter.
		widenedObjectType = c.withThisFor(widenedObjectType, tp, propertyName)
	}

	if strings.HasPrefix(propertyName, "#") {
		c.checkPrivateMethodWrite(node)
		target := widenedObjectType
		if generic, ok := target.(*types.GenericType); ok {
			target = generic.Body // a generic class's constructor
		}
		if obj, ok := target.(*types.ObjectType); ok {
			if t, handled := c.checkPrivateNameAccess(node, obj); handled {
				node.SetComputedType(t)
				return
			}
		}
	}

	var resultType types.Type = types.Never // Default to Never if property not found/invalid access

	// 4. Handle different base types
	if widenedObjectType == types.Any {
		resultType = types.Any // Property access on 'any' results in 'any'
		c.checkPrivateNameOnAny(node)
	} else if widenedObjectType == types.String {
		if propertyName == "length" {
			resultType = types.Number // string.length is number
		} else {
			// Check prototype registry for String methods
			if methodType := c.env.GetPrimitivePrototypeMethodType("string", propertyName); methodType != nil {
				resultType = methodType
			} else {
				c.reportPropertyNotFound(node.Property, node.Object, propertyName, "string")
				// resultType remains types.Never
			}
		}
	} else if widenedObjectType == types.Number {
		// Check prototype registry for Number methods
		if methodType := c.env.GetPrimitivePrototypeMethodType("number", propertyName); methodType != nil {
			resultType = methodType
		} else {
			c.reportPropertyNotFound(node.Property, node.Object, propertyName, "number")
			// resultType remains types.Never
		}
	} else if widenedObjectType == types.RegExp {
		// Check prototype registry for RegExp methods and properties
		if methodType := c.env.GetPrimitivePrototypeMethodType("RegExp", propertyName); methodType != nil {
			resultType = methodType
		} else {
			c.reportPropertyNotFound(node.Property, node.Object, propertyName, "RegExp")
			// resultType remains types.Never
		}
	} else if widenedObjectType == types.Symbol {
		// Check prototype registry for Symbol methods and properties
		if methodType := c.env.GetPrimitivePrototypeMethodType("symbol", propertyName); methodType != nil {
			resultType = methodType
		} else {
			c.reportPropertyNotFound(node.Property, node.Object, propertyName, "symbol")
			// resultType remains types.Never
		}
	} else {
		// Use a type switch for struct-based types
		switch obj := widenedObjectType.(type) {
		case *types.ArrayType:
			if propertyName == "length" {
				resultType = types.Number // Array.length is number
			} else {
				// Check prototype registry for Array methods
				if methodType := c.env.GetPrimitivePrototypeMethodType("array", propertyName); methodType != nil {
					// If the method is generic, instantiate it with the array's element type
					resultType = c.instantiateGenericMethod(methodType, obj.ElementType)
				} else {
					c.reportPropertyNotFound(node.Property, node.Object, propertyName, obj.String())
					// resultType remains types.Never
				}
			}
		case *types.TupleType:
			if propertyName == "length" {
				resultType = tupleLengthType(obj)
			} else if methodType := c.env.GetPrimitivePrototypeMethodType("array", propertyName); methodType != nil {
				resultType = c.instantiateGenericMethod(methodType, getTupleElementUnion(obj))
			} else {
				c.reportPropertyNotFound(node.Property, node.Object, propertyName, obj.String())
			}
		case *types.ObjectType: // <<< MODIFIED CASE
			// Check if this is a function and we're accessing 'prototype'
			if propertyName == "prototype" && obj != nil && obj.IsCallable() {
				// Function.prototype returns 'any' in TypeScript to allow dynamic assignment
				resultType = types.Any
				debugPrintf("// [Checker MemberExpr] Function.prototype access, returning 'any' type\n")
			} else {
				// Look for the property in the object's fields, including inherited properties
				fieldType, exists := obj.EffectiveProperty(propertyName)
				if exists {
					// Property found - check access control for class types
					// tsc's checkPropertyAccessibilityAtLocation: a super access
					// failing these is not checked for accessibility as well.
					superDenied := false
					if _, isSuper := node.Object.(*parser.SuperExpression); isSuper {
						info := obj.GetMemberAccessInfo(propertyName)
						if c.target() < 2015 {
							// Before ES2015 super reaches only the base's methods.
							if info != nil && !info.IsMethod {
								c.addErrorWithCode(node.Property, "TS2340", "Only public and protected methods of the base class are accessible via the 'super' keyword.")
								superDenied = true
							}
						} else if info != nil && info.IsField && !info.IsStatic {
							// A field lives on the instance, not the base prototype.
							c.addErrorWithCode(node.Property, errors.TS2855, fmt.Sprintf("Class field '%s' defined by the parent class is not accessible in the child class via super.", propertyName))
							superDenied = true
						}
					}
					if !superDenied {
						c.checkMemberAccessible(obj, propertyName, node.Property, node.Object, false)
					}

					if fieldType == nil { // Should ideally not happen if checker populates correctly
						c.addError(node.Property, fmt.Sprintf("internal checker error: property '%s' has nil type in ObjectType", propertyName))
						resultType = types.Never
					} else {
						resultType = fieldType
						// Optional properties have type T | undefined
						if obj.IsPropertyOptional(propertyName) {
							resultType = types.NewUnionType(fieldType, types.Undefined)
						}
					}
				} else {
					// Property not found in explicit properties. Object.prototype's
					// members come before an index signature, as tsc's apparent
					// type has them (`rec.hasOwnProperty` on a Record<string, unknown>).
					if len(obj.IndexSigs()) > 0 {
						if methodType := c.env.GetPrimitivePrototypeMethodType("object", propertyName); methodType != nil {
							resultType = methodType
						}
					}
					if resultType == types.Never && len(obj.IndexSigs()) > 0 {
						if checkerDebug {
							debugPrintf("// [Checker MemberExpr] Property '%s' not found, checking %d index signatures\n", propertyName, len(obj.IndexSigs()))
						}
						for _, indexSig := range obj.IndexSigs() {
							// For string index signatures, allow any string property access
							if indexSig.KeyType == types.String {
								resultType = indexSig.ValueType
								if checkerDebug {
									debugPrintf("// [Checker MemberExpr] Property '%s' matches string index signature: %s\n", propertyName, resultType.String())
								}
								break
							}
							// TODO: Handle number index signatures, symbol index signatures, etc.
						}
					}

					if resultType == types.Never && propertyName == "prototype" && len(obj.ConstructSigs()) > 0 && obj.ConstructSigs()[0].ReturnType != nil {
						// A class constructor's `prototype` is an instance of the class.
						resultType = obj.ConstructSigs()[0].ReturnType
					}

					if resultType == types.Never {
						if obj.IsCallable() || obj.IsConstructable() {
							// Check for function prototype methods if this is a callable object
							if methodType := c.strictBindCallApplyType(obj, propertyName); methodType != nil {
								resultType = methodType
							} else if methodType := c.env.GetPrimitivePrototypeMethodType("function", propertyName); methodType != nil {
								resultType = methodType
								if checkerDebug {
									debugPrintf("// [Checker MemberExpr] Found function prototype method '%s': %s\n", propertyName, methodType.String())
								}
							} else {
								// NEW: Check for Object prototype methods for all objects
								if methodType := c.env.GetPrimitivePrototypeMethodType("object", propertyName); methodType != nil {
									resultType = methodType
									if checkerDebug {
										debugPrintf("// [Checker MemberExpr] Found object prototype method '%s': %s\n", propertyName, methodType.String())
									}
								} else {
									// Property not found
									c.reportPropertyNotFound(node.Property, node.Object, propertyName, obj.String())
									// resultType remains types.Never
								}
							}
						} else {
							// NEW: Check for Object prototype methods for all objects
							if methodType := c.env.GetPrimitivePrototypeMethodType("object", propertyName); methodType != nil {
								resultType = methodType
								if checkerDebug {
									debugPrintf("// [Checker MemberExpr] Found object prototype method '%s': %s\n", propertyName, methodType.String())
								}
							} else if obj.JSLiteral && !c.noImplicitAny {
								// a JS object literal is open-ended (tsc's isJSLiteralType)
								resultType = types.Any
							} else {
								// Property not found
								c.reportPropertyNotFound(node.Property, node.Object, propertyName, obj.String())
								// resultType remains types.Never
							}
						}
					}
				}
			}
		case *types.IntersectionType:
			// Handle property access on intersection types
			var propType types.Type
			known := c.genericMembersConstrained(c.apparentType(obj))
			if apparent, ok := c.withThisFor(known, obj, propertyName).(*types.IntersectionType); ok {
				propType = c.getPropertyTypeFromIntersection(apparent, propertyName)
			} else {
				propType = c.getPropertyTypeFromType(known, propertyName, false)
			}
			if propType == types.Never && (!c.typeHasProperty(known, propertyName) || c.hasConflictingDiscriminant(obj)) {
				c.addErrorWithCode(node.Property, errors.TS2339, fmt.Sprintf("Property '%s' does not exist on type '%s'.", propertyName, obj.String()))
			}
			propType = c.bindReceiver(propType, obj)
			resultType = propType
		case *types.ReadonlyType:
			// Handle property access on readonly types
			// Delegate to the inner type for property lookup
			innerType := obj.InnerType

			// Check property access on the inner type
			if innerType == types.Any {
				// For Readonly<any>, allow any property access
				resultType = types.Any
			} else {
				switch innerObj := innerType.(type) {
				case *types.ObjectType:
					if propType, exists := innerObj.Props()[propertyName]; exists {
						// Property exists, return its type (not wrapped in readonly for reading)
						resultType = propType
					} else {
						// Check if property is optional
						isOptional := innerObj.OptionalProps() != nil && innerObj.OptionalProps()[propertyName]
						if !isOptional {
							c.addError(node.Property, fmt.Sprintf("property '%s' does not exist on readonly type", propertyName))
							resultType = types.Never
						} else {
							resultType = types.Undefined // Optional property that doesn't exist
						}
					}
				default:
					// For non-object inner types, we can't access properties
					c.addError(node.Object, fmt.Sprintf("property access is not supported on readonly %s", innerType.String()))
					resultType = types.Never
				}
			}
		case *types.MappedType:
			// Handle property access on mapped types by expanding them first
			if checkerDebug {
				debugPrintf("// [Checker MemberExpr] Found mapped type, expanding for property access: %s\n", obj.String())
			}
			expandedType := c.expandIfMappedType(obj)
			if expandedObj, ok := expandedType.(*types.ObjectType); ok {
				if checkerDebug {
					debugPrintf("// [Checker MemberExpr] Mapped type expanded to ObjectType: %s\n", expandedObj.String())
				}
				if propType, exists := expandedObj.Props()[propertyName]; exists {
					resultType = propType
					if expandedObj.IsPropertyOptional(propertyName) {
						resultType = types.NewUnionType(propType, types.Undefined)
					}
					if checkerDebug {
						debugPrintf("// [Checker MemberExpr] Found property '%s' in expanded type: %s\n", propertyName, propType.String())
					}
				} else {
					// Object.prototype's members, then index signatures,
					// before reporting an error.
					found := false
					if methodType := c.env.GetPrimitivePrototypeMethodType("object", propertyName); methodType != nil {
						resultType = methodType
						found = true
					}
					for _, sig := range expandedObj.IndexSigs() {
						if found {
							break
						}
						if sig.KeyType == types.String || sig.KeyType == types.Any {
							resultType = sig.ValueType
							found = true
							break
						}
					}
					if !found {
						// Check if property is optional
						isOptional := expandedObj.OptionalProps() != nil && expandedObj.OptionalProps()[propertyName]
						if !isOptional {
							c.reportPropertyNotFound(node.Property, node.Object, propertyName, obj.String())
							resultType = types.Never
						} else {
							resultType = types.Undefined
						}
					}
				}
			} else if expandedType == types.Any {
				// Mapped type expanded to any (e.g., Readonly<any>)
				debugPrintf("// [Checker MemberExpr] Mapped type expanded to any, allowing property access\n")
				resultType = types.Any
			} else {
				if checkerDebug {
					debugPrintf("// [Checker MemberExpr] Mapped type expansion failed, result: %T %s\n", expandedType, expandedType.String())
				}
				// FIXME: any where the members known are not modelled.
				resultType = types.Any
				if known := c.knownMappedMembers(obj); known != nil {
					if t := c.getPropertyTypeFromType(known, propertyName, false); t != nil && t != types.Never {
						resultType = t
					} else if methodType := c.env.GetPrimitivePrototypeMethodType("object", propertyName); methodType != nil {
						resultType = methodType
					} else {
						c.reportPropertyNotFound(node.Property, node.Object, propertyName, obj.String())
						resultType = types.Never
					}
				}
			}
		case *types.InstantiatedType:
			// Handle property access on instantiated generic types (like Map<K,V>)
			substitutedType := obj.Substitute()
			if substitutedType != nil {
				// Create a temporary member expression to re-check with the substituted type
				// but avoid infinite recursion by using the substituted type directly
				switch subst := substitutedType.(type) {
				case *types.ObjectType:
					// Look for the property in the substituted object's fields
					fieldType, exists := subst.Props()[propertyName]
					if exists {
						resultType = fieldType
					} else {
						c.addErrorWithCode(node.Property, errors.TS2339, fmt.Sprintf("Property '%s' does not exist on type '%s'.", propertyName, obj.String()))
						// resultType remains types.Never
					}
				case *types.UnionType:
					// A generic whose body is a union (IteratorResult<T>): the
					// property of each member.
					if t := c.getPropertyTypeFromType(subst, propertyName, false); t != nil && t != types.Never {
						resultType = t
					} else {
						c.addErrorWithCode(node.Property, errors.TS2339, fmt.Sprintf("Property '%s' does not exist on type '%s'.", propertyName, obj.String()))
					}
				default:
					// For other substituted types, recursively check member access
					// We need to temporarily change the object type and re-check
					savedObjectType := node.Object.GetComputedType()
					node.Object.SetComputedType(substitutedType)
					c.checkMemberExpression(node)
					resultType = node.GetComputedType()
					node.Object.SetComputedType(savedObjectType)
					return // Skip setting the computed type again at the end
				}
			} else {
				c.addError(node.Object, fmt.Sprintf("failed to substitute generic type %s", obj.String()))
				// resultType remains types.Never
			}
		case *types.TypeParameterType:
			// Handle property access on type parameters
			if obj.Parameter != nil && obj.Parameter.Constraint != nil {
				// If the type parameter has a constraint, check property access on the constraint
				constraintType := obj.Parameter.Constraint
				if checkerDebug {
					debugPrintf("// [Checker MemberExpr] Type parameter '%s' has constraint: %s, checking property '%s'\n",
						obj.Parameter.Name, constraintType.String(), propertyName)
				}

				// Use the helper function to get property type from the constraint
				resultType = c.getPropertyTypeFromType(c.withThisFor(constraintType, obj, propertyName), propertyName, false)
				resultType = c.bindReceiver(resultType, obj)
			} else {
				// For unconstrained type parameters, allow property access but return 'any'
				// This is because the type parameter could be instantiated with any type that has this property
				resultType = types.Any
				debugPrintf("// [Checker MemberExpr] Unconstrained type parameter, allowing property access: %s\n", propertyName)
			}
		case *types.UnionType:
			// For union types, check if the property exists on all members
			var possibleTypes []types.Type
			allMembersHaveProperty := true
			literalMissing := false // an object literal member lacks it: undefined there

			// null/undefined members are reported once (TS18047/18048/...) and
			// the access is then checked against what remains.
			var unionMembers []types.Type
			if remaining, ok := c.stripNullishObject(node.Object, obj); !ok {
				unionMembers = nil
				resultType = types.Any
			} else if remainingUnion, isUnion := remaining.(*types.UnionType); isUnion {
				unionMembers = remainingUnion.Types
			} else if remaining == nil || remaining == types.Never {
				unionMembers = nil
				resultType = types.Any
			} else {
				// One member is left: the access is the plain one on it.
				c.checkMemberExpressionOn(node, remaining)
				return
			}
			if len(unionMembers) == 0 {
				break
			}
			// A generic method of a union of arrays is called on the array of
			// their elements, as tsc does since 5.2:
			// (string[] | number[]).map(x => ...) takes x: string | number.
			if len(unionMembers) > 1 {
				if _, generic := c.env.GetPrimitivePrototypeMethodType("array", propertyName).(*types.GenericType); generic {
					var elems []types.Type
					readonly := false
					for _, m := range unionMembers {
						if types.IsReadonlyArrayLike(m) {
							readonly = true
						}
						var elem types.Type
						switch arr := stripReadonlyArrays(m).(type) {
						case *types.ArrayType:
							elem = arr.ElementType
						case *types.TupleType:
							elem = getTupleElementUnion(arr)
						}
						if elem == nil || readonly && slices.Contains(arrayMutators, propertyName) {
							elems = nil
							break
						}
						elems = append(elems, elem)
					}
					if elems != nil {
						unionMembers = []types.Type{&types.ArrayType{ElementType: types.NewUnionType(elems...)}}
					}
				}
			}

			for _, memberType := range unionMembers {
				// Create a temporary member expression to check this member type
				memberHasProperty := false
				var memberResultType types.Type

				// A type of another module in an import cycle, named before
				// that declared it.
				if ref, ok := memberType.(*types.GenericTypeAliasForwardReference); ok {
					if inst := c.instantiateAliasReference(ref); inst != nil {
						memberType = inst
					}
				}

				// A generic interface member (`ReadableStreamReadDoneResult<T>`)
				// is read through its instantiated body.
				if instMember, ok := memberType.(*types.InstantiatedType); ok {
					if body := instMember.Substitute(); body != nil {
						memberType = body
					}
				}

				// Check what type this member would produce for the property
				switch member := memberType.(type) {
				case *types.ObjectType:
					if fieldType, exists := member.EffectiveProperty(propertyName); exists {
						memberHasProperty = true
						memberResultType = fieldType
						if member.IsPropertyOptional(propertyName) {
							memberResultType = types.NewUnionType(fieldType, types.Undefined)
						}
					} else {
						// Object.prototype's members come before an index
						// signature, as above.
						if len(member.IndexSigs()) > 0 {
							if methodType := c.env.GetPrimitivePrototypeMethodType("object", propertyName); methodType != nil {
								memberHasProperty = true
								memberResultType = methodType
							}
						}
						for _, sig := range member.IndexSigs() {
							if memberHasProperty {
								break
							}
							if sig.KeyType == types.String || sig.KeyType == types.Any {
								memberHasProperty = true
								memberResultType = sig.ValueType
								break
							}
						}
					}
				case *types.ArrayType:
					if propertyName == "length" {
						memberHasProperty = true
						memberResultType = types.Number
					} else if methodType := c.env.GetPrimitivePrototypeMethodType("array", propertyName); methodType != nil {
						memberHasProperty = true
						memberResultType = c.instantiateGenericMethod(methodType, member.ElementType)
					}
				case *types.TupleType:
					memberResultType = c.arrayMemberType(member, propertyName)
					memberHasProperty = memberResultType != nil
				case *types.ReadonlyType:
					if !slices.Contains(arrayMutators, propertyName) {
						memberResultType = c.arrayMemberType(member.InnerType, propertyName)
						memberHasProperty = memberResultType != nil
					}
				case *types.IntersectionType:
					// As a lone intersection is read (see the case above).
					var propType types.Type
					if apparent, ok := c.apparentType(member).(*types.IntersectionType); ok {
						propType = c.getPropertyTypeFromIntersection(apparent, propertyName)
					} else {
						propType = c.getPropertyTypeFromType(c.apparentType(member), propertyName, false)
					}
					if propType != nil && propType != types.Never {
						memberHasProperty = true
						memberResultType = propType
					}
				default:
					// Check primitive prototypes for string, number, boolean, symbol, RegExp
					var prototypeName string
					primMember := memberType
					if lit, ok := memberType.(*types.LiteralType); ok {
						// Literal members expose their primitive's prototype.
						switch {
						case lit.Value.Type() == vm.TypeString:
							primMember = types.String
						case lit.Value.IsNumber():
							primMember = types.Number
						case lit.Value.Type() == vm.TypeBoolean:
							primMember = types.Boolean
						case lit.Value.Type() == vm.TypeBigInt:
							primMember = types.BigInt
						}
					} else if em, ok := memberType.(*types.EnumMemberType); ok {
						// An enum's value has the members of a number or string.
						primMember = types.Number
						if _, isString := em.Value.(string); isString {
							primMember = types.String
						}
					}
					switch primMember {
					case types.BigInt:
						prototypeName = "bigint"
					case types.String:
						prototypeName = "string"
					case types.Number:
						prototypeName = "number"
					case types.Boolean:
						prototypeName = "boolean"
					case types.Symbol:
						prototypeName = "symbol"
					case types.RegExp:
						prototypeName = "RegExp"
					}
					if prototypeName == "string" && propertyName == "length" {
						memberHasProperty = true
						memberResultType = types.Number
					} else if prototypeName != "" {
						if methodType := c.env.GetPrimitivePrototypeMethodType(prototypeName, propertyName); methodType != nil {
							memberHasProperty = true
							memberResultType = methodType
						}
					}
				}

				if _, isObj := memberType.(*types.ObjectType); !memberHasProperty && (isObj || memberType == types.NonPrimitive) {
					// Every object type has Object.prototype's members.
					if methodType := c.env.GetPrimitivePrototypeMethodType("object", propertyName); methodType != nil {
						memberHasProperty = true
						memberResultType = methodType
					}
				}

				if memberHasProperty {
					possibleTypes = append(possibleTypes, memberResultType)
				} else if obj, ok := memberType.(*types.ObjectType); ok && obj.ObjectLiteral {
					literalMissing = true
				} else {
					allMembersHaveProperty = false
					break
				}
			}

			if literalMissing && len(possibleTypes) > 0 {
				possibleTypes = append(possibleTypes, types.Undefined)
			}
			if allMembersHaveProperty && unionAccessConflict(unionMembers, propertyName) {
				allMembersHaveProperty = false
			}
			if allMembersHaveProperty && len(possibleTypes) > 0 {
				// All members have the property, create union of result types
				if len(possibleTypes) == 1 {
					resultType = possibleTypes[0]
				} else {
					resultType = types.NewUnionType(possibleTypes...)
				}
			} else {
				c.reportPropertyNotFound(node.Property, node.Object, propertyName, types.NewUnionType(unionMembers...).String())
				resultType = types.Never
			}
		case *types.EnumType:
			// Handle property access on enum types (enum member access)
			if memberType, exists := obj.Members[propertyName]; exists {
				resultType = memberType.AsFresh()
				if checkerDebug {
					debugPrintf("// [Checker MemberExpr] Found enum member '%s.%s': %s\n", obj.Name, propertyName, memberType.String())
				}
			} else if ns := c.env.ResolveMergedNamespace(obj.Name); ns != nil && ns.ValueShape.Props()[propertyName] != nil {
				// A namespace merged with the enum adds its exports to the
				// enum object.
				resultType = ns.ValueShape.Props()[propertyName]
			} else {
				c.addErrorWithCode(node.Property, errors.TS2339, fmt.Sprintf("Property '%s' does not exist on type 'typeof %s'.", propertyName, obj.Name))
				resultType = types.Never
			}
		case *types.ForwardReferenceType:
			// Handle static member access on forward reference (class name used within class)
			resultType = c.handleForwardReferenceStaticAccess(obj, propertyName, node)
		case *types.ParameterizedForwardReferenceType:
			// Handle property access on parameterized generic types like LinkedNode<T>
			if checkerDebug {
				debugPrintf("// [Checker MemberExpr] ParameterizedForwardReferenceType: %s, property: %s\n", obj.String(), propertyName)
			}

			// The issue is that during method body checking, the generic class might not be fully resolved yet
			// Instead of trying to resolve the constructor, resolve the ParameterizedForwardReferenceType directly
			resolvedType := c.resolveParameterizedForwardReference(obj)
			if resolvedType != nil {
				if checkerDebug {
					debugPrintf("// [Checker MemberExpr] Resolved ParameterizedForwardReferenceType to: %T = %s\n", resolvedType, resolvedType.String())
				}
				if objType, ok := resolvedType.(*types.ObjectType); ok {
					// Check if the property exists on the resolved type
					if propType, exists := objType.Props()[propertyName]; exists {
						resultType = propType
						if checkerDebug {
							debugPrintf("// [Checker MemberExpr] Found property '%s' on resolved type: %s\n", propertyName, propType.String())
						}
					} else {
						c.reportPropertyNotFound(node.Property, node.Object, propertyName, resolvedType.String())
						resultType = types.Never
					}
				} else {
					c.addError(node.Object, fmt.Sprintf("resolved type %s is not an object type", resolvedType.String()))
					resultType = types.Never
				}
			} else {
				c.addError(node.Object, fmt.Sprintf("could not resolve parameterized forward reference %s", obj.String()))
				resultType = types.Never
			}
		case *types.TypeAliasForwardReference:
			// Handle property access on type alias forward reference
			// Resolve the forward reference to the actual type
			debugPrintf("// [Checker MemberExpr] TypeAliasForwardReference: %s, property: %s\n", obj.AliasName, propertyName)
			resolvedAlias, found := c.env.ResolveType(obj.AliasName)
			if !found && obj.Resolve != nil {
				// An alias of another module, which this one does not name.
				resolvedAlias = obj.Resolve()
				found = resolvedAlias != nil
			}
			if found {
				if _, stillForward := resolvedAlias.(*types.TypeAliasForwardReference); !stillForward {
					// Type has been resolved - recursively check property access
					if checkerDebug {
						debugPrintf("// [Checker MemberExpr] Resolved type alias '%s' to: %T = %s\n", obj.AliasName, resolvedAlias, resolvedAlias.String())
					}
					c.checkMemberExpressionOn(node, resolvedAlias)
					return // Skip setting the computed type again at the end
				}
			}
			c.addError(node.Object, fmt.Sprintf("could not resolve type alias '%s'", obj.AliasName))
			resultType = types.Never
		case *types.ObjectTypeMarker:
			// typeof x === "object" narrows to object type marker
			// Property access on object type returns any (same as TypeScript)
			resultType = types.Any
		case *types.GenericType:
			// A generic class's constructor: static members live on the body.
			if body, isObj := obj.Body.(*types.ObjectType); isObj {
				if propType, exists := body.Props()[propertyName]; exists {
					resultType = propType
				} else if propertyName == "prototype" || c.classHasExtendsClause(strings.TrimSuffix(obj.Name, "Constructor")) {
					// Statics inherited from a base class are not copied onto the body.
					resultType = types.Any
				} else {
					c.addErrorWithCode(node.Property, errors.TS2339, fmt.Sprintf("Property '%s' does not exist on type 'typeof %s'.", propertyName, strings.TrimSuffix(obj.Name, "Constructor")))
				}
			} else {
				resultType = types.Any
			}
		default:
			// This covers cases where widenedObjectType was not String, Any, ArrayType, ObjectType, etc.
			// e.g., trying to access property on number, boolean, null, undefined
			if widenedObjectType == types.Null || widenedObjectType == types.Undefined {
				c.reportNullishObject(node.Object, widenedObjectType)
				resultType = types.Any
			} else if widenedObjectType == types.Unknown {
				c.reportUnknownObject(node.Object)
				c.checkPrivateNameOnAny(node)
				resultType = types.Any
			} else {
				resultType = c.primitivePropertyType(widenedObjectType, propertyName, node)
			}
		}
	}

	// A failed property access has TypeScript's errorType (any-like), which
	// suppresses follow-on diagnostics; never would cascade into bogus errors.
	if resultType == types.Never && c.reports > reportsBefore {
		resultType = types.Any
	}

	// The value read from a readonly property is its plain type: the
	// ReadonlyType wrapper marks the property slot (checked on assignment
	// against the declared type) and means nothing on a primitive value,
	// where it broke arithmetic on `static readonly x = 1`.
	if ro, ok := resultType.(*types.ReadonlyType); ok {
		switch ro.InnerType.(type) {
		case *types.ArrayType, *types.TupleType, *types.ObjectType:
		default:
			resultType = ro.InnerType
		}
	}

	// 5. Set the computed type on the MemberExpression node itself
	resultType = c.readMember(resultType)
	node.SetComputedType(resultType)
	if checkerDebug {
		debugPrintf("// [Checker MemberExpr] ObjectType: %s, Property: %s, ResultType: %s\n", objectType.String(), propertyName, resultType.String())
	}
}

// handleForwardReferenceStaticAccess handles static member access on a forward reference
func (c *Checker) handleForwardReferenceStaticAccess(forwardRef *types.ForwardReferenceType, propertyName string, node *parser.MemberExpression) types.Type {
	// For forward references, we need to check if we're accessing static members
	// of the class currently being defined. Use the current class context.

	// First, try to look up the resolved constructor type
	constructorType, _, exists := c.env.Resolve(forwardRef.ClassName)
	if exists {
		// Check if it's an ObjectType with static members
		if objType, ok := constructorType.(*types.ObjectType); ok {
			// Look for static property in the constructor object
			if propType, exists := objType.Props()[propertyName]; exists {
				return propType
			}

			// Check if it's a call signature (static method)
			for _, callSig := range objType.CallSigs() {
				if callSig.ParameterTypes != nil {
					// This is a static method call - return the method type
					return types.NewFunctionType(callSig)
				}
			}
		}

		// Handle generic class constructors
		if genericType, ok := constructorType.(*types.GenericType); ok {
			if constructorObj, ok := genericType.Body.(*types.ObjectType); ok {
				if propType, exists := constructorObj.Props()[propertyName]; exists {
					return propType
				}
			}
		}
	}

	// If the constructor type is not yet resolved, this is likely a self-reference
	// within the class being defined. For now, allow access to any static member
	// and let the compiler/runtime handle the validation.
	return types.Any // Allow static access during class definition
}

func (c *Checker) checkIndexExpression(node *parser.IndexExpression) {
	if len(c.expandoNames) > 0 {
		c.declareExpandoRead(node)
	}
	if key, ok := node.Index.(*parser.StringLiteral); ok && c.checkGlobalThisMember(node.Left, key.Value, node.Left) {
		node.SetComputedType(types.Any)
		return
	}
	// 1. Visit the base expression (array/object)
	c.visit(node.Left)
	leftType := node.Left.GetComputedType()

	// 2. Visit the index expression
	c.visit(node.Index)
	indexType := node.Index.GetComputedType()

	var resultType types.Type = types.Any // Default result type on error

	// Defensive check: if leftType is nil, default to Any
	if leftType == nil {
		debugPrintf("// [Checker IndexExpr] Warning: left expression has nil type, defaulting to Any\n")
		leftType = types.Any
	}

	// Defensive check: if indexType is nil, default to Any
	if indexType == nil {
		debugPrintf("// [Checker IndexExpr] Warning: index expression has nil type, defaulting to Any\n")
		indexType = types.Any
	}

	// Widen literal types to their base types before checking indexability
	// This allows "lol"[1] to be treated as string[number]
	leftType = c.rel.GetWidenedType(leftType)

	// Expand MappedType (e.g., Record<string, string>) to ObjectType with index signatures
	unexpanded := leftType
	leftType = c.expandIfMappedType(leftType)
	// A mapped type over a type parameter's keys expands to no members here
	// while tsc keeps it generic: nothing can be said about a key it lacks.
	// Likewise a type parameter, widened to its constraint above.
	expandedObj, _ := leftType.(*types.ObjectType)
	_, generic := node.Left.GetComputedType().(*types.TypeParameterType)
	generic = generic || unexpanded != leftType && expandedObj != nil && types.IsEmptyObjectType(expandedObj)
	if leftType == types.NonPrimitive || leftType == types.Unknown && !c.strictNullChecks {
		leftType = types.NewObjectType() // the apparent type of `object` is {}
	}

	isIndexStringLiteral := false
	var indexStringValue string
	if litIndex, ok := indexType.(*types.LiteralType); ok && litIndex.Value.Type() == vm.TypeString {
		isIndexStringLiteral = true
		indexStringValue = vm.AsString(litIndex.Value)
	}

	// A well-known symbol key names a member: x[Symbol.hasInstance].
	if obj, isObj := leftType.(*types.ObjectType); isObj && indexType != types.Any && c.rel.IsAssignable(indexType, types.Symbol) {
		if key, ok := wellKnownSymbolKey(node.Index); ok {
			if propType, found := obj.EffectiveProperty(key); found && propType != nil {
				node.SetComputedType(propType)
				return
			}
		}
	}

	// 3. Check base type (allow Array for now)
	// First handle the special case of 'any'
	if t, ok := c.elementAccessType(node, node.Left.GetComputedType(), indexType); ok {
		resultType = t
	} else if leftType == types.Any {
		// Indexing into 'any' always returns 'any' - this is standard TypeScript behavior
		resultType = types.Any
	} else {
		switch base := leftType.(type) {
		case *types.ArrayType:
			// Base is ArrayType
			// 4. Check index type (number for array elements, string/symbol for properties)
			if c.rel.IsAssignable(indexType, types.Number) {
				// Numeric index - accessing array elements
				if base.ElementType != nil {
					resultType = base.ElementType
				} else {
					resultType = types.Unknown
				}
			} else if c.rel.IsAssignable(indexType, types.String) || c.rel.IsAssignable(indexType, types.Symbol) {
				// String or Symbol index - accessing array properties (like Symbol.iterator)
				resultType = types.Any // Arrays can have arbitrary properties
			} else {
				c.addError(node.Index, fmt.Sprintf("array index must be of type number, string, or symbol, got %s", indexType.String()))
				resultType = types.Any
			}

		case *types.TupleType:
			// Base is TupleType - can index with numeric literal or general number
			if c.rel.IsAssignable(indexType, types.Number) {
				// Check if the index is a numeric literal - if so, we can get the exact element type
				if litIndex, ok := indexType.(*types.LiteralType); ok && litIndex.Value.IsNumber() {
					indexValue := vm.AsNumber(litIndex.Value)
					idx := int(indexValue)
					if idx >= 0 && idx < len(base.ElementTypes) {
						// Valid index into fixed elements
						resultType = base.ElementTypes[idx]
						if checkerDebug {
							debugPrintf("// [Checker IndexExpr] Tuple literal index %d -> %s\n", idx, resultType.String())
						}
					} else if base.RestElementType != nil && idx >= len(base.ElementTypes) {
						// Index into rest element
						resultType = tupleRestElement(base)
						if checkerDebug {
							debugPrintf("// [Checker IndexExpr] Tuple rest index %d -> %s\n", idx, resultType.String())
						}
					} else {
						if indexValue < 0 {
							c.addErrorWithCode(node.Index, errors.TS2514, "A tuple type cannot be indexed with a negative value.")
						} else {
							c.reportTupleBounds(node, base, idx)
						}
						resultType = types.Undefined
						debugPrintf("// [Checker IndexExpr] Tuple index %d out of bounds\n", idx)
					}
				} else {
					// General number index - return union of all possible element types
					resultType = getTupleElementUnion(base)
					if checkerDebug {
						debugPrintf("// [Checker IndexExpr] Tuple general number index -> %s\n", resultType.String())
					}
				}
			} else if c.rel.IsAssignable(indexType, types.String) || c.rel.IsAssignable(indexType, types.Symbol) {
				// String or Symbol index - accessing tuple properties (like length, Symbol.iterator)
				resultType = types.Any
			} else {
				c.addError(node.Index, fmt.Sprintf("tuple index must be of type number, string, or symbol, got %s", indexType.String()))
				resultType = types.Any
			}

		case *types.ObjectType:
			// Base is ObjectType
			// Index must be string or number (or any)
			widenedIndexType := c.rel.GetWidenedType(indexType)

			if widenedIndexType == types.String || widenedIndexType == types.Number || widenedIndexType == types.Symbol || widenedIndexType == types.Any {
				if isIndexStringLiteral {
					// Index is a specific string literal, look it up directly
					propType, exists := base.Props()[indexStringValue]
					if exists {
						if propType == nil { // Safety check
							resultType = types.Never
							c.addError(node.Index, fmt.Sprintf("internal checker error: property '%s' has nil type", indexStringValue))
						} else {
							resultType = propType
						}
					} else {
						// Check index signatures before defaulting to any; a
						// numeric name takes the number index signature first.
						found := false
						if isNumericPropertyName(indexStringValue) {
							for _, sig := range base.IndexSigs() {
								if sig.KeyType == types.Number && !sig.IsMapped && !sig.Synthetic {
									resultType = sig.ValueType
									found = true
									break
								}
							}
						}
						for _, sig := range base.IndexSigs() {
							if found {
								break
							}
							if sig.KeyType == types.String || sig.KeyType == types.Any {
								resultType = sig.ValueType
								found = true
								break
							}
						}
						if !found {
							resultType = types.Any
							c.reportImplicitAnyIndex(node, base, leftType.String(), indexStringValue, indexType)
						}
					}
				} else {
					// Index is a general string/number/any - check index signatures
					found := false
					for _, sig := range base.IndexSigs() {
						w := c.rel.GetWidenedType(indexType)
						if sig.KeyType == w || sig.KeyType == types.Any {
							resultType = sig.ValueType
							found = true
							break
						}
					}
					if !found {
						resultType = types.Any
						if v := stringIndexValueType(base); v != nil {
							if w := c.rel.GetWidenedType(indexType); w == types.Number {
								resultType = v // a string signature covers number keys
							}
						} else if !generic {
							c.reportUnindexableKey(node, base, leftType.String(), indexType)
						}
					}
				}
			} else {
				// Invalid index type for object
				c.reportInvalidIndexType(node, indexType)
				// resultType remains Error
			}

		case *types.UnionType:
			// Handle index access on union types
			// For each member of the union that supports indexing, collect the result types
			var possibleTypes []types.Type
			allMembersSupported := true

			for _, memberType := range base.Types {
				switch member := memberType.(type) {
				case *types.ObjectType:
					// Check if this member supports the index type
					widenedIndexType := c.rel.GetWidenedType(indexType)
					if widenedIndexType == types.String || widenedIndexType == types.Number || widenedIndexType == types.Symbol || widenedIndexType == types.Any {
						// For union types with object members, we can't determine the specific property
						// Return 'any' for the property access (conservative approach)
						possibleTypes = append(possibleTypes, types.Any)
					} else {
						allMembersSupported = false
						break
					}
				case *types.ArrayType:
					// Check if index is number for array member
					if c.rel.IsAssignable(indexType, types.Number) {
						if member.ElementType != nil {
							possibleTypes = append(possibleTypes, member.ElementType)
						} else {
							possibleTypes = append(possibleTypes, types.Unknown)
						}
					} else {
						allMembersSupported = false
						break
					}
				case *types.Primitive:
					if member == types.String {
						if c.rel.IsAssignable(indexType, types.Number) {
							// Numeric index - string character access
							possibleTypes = append(possibleTypes, types.String)
						} else if c.rel.IsAssignable(indexType, types.String) || c.rel.IsAssignable(indexType, types.Symbol) {
							// String/Symbol index - string property access
							possibleTypes = append(possibleTypes, types.Any)
						} else {
							allMembersSupported = false
							break
						}
					} else {
						allMembersSupported = false
						break
					}
				default:
					// This member doesn't support indexing
					allMembersSupported = false
				}
			}

			if allMembersSupported && len(possibleTypes) > 0 {
				// All members support indexing, create union of result types
				resultType = types.NewUnionType(possibleTypes...)
			} else {
				// Some members don't support indexing
				c.reportNonIndexable(node, leftType)
			}

		case *types.Primitive:
			// Allow indexing on strings?
			if base == types.String {
				// 4. Check index type (number for string characters, string/symbol for properties)
				if c.rel.IsAssignable(indexType, types.Number) {
					// Numeric index - accessing string characters
					resultType = types.String
				} else if isIndexStringLiteral && isNumericPropertyName(indexStringValue) {
					// "0" indexes a character just like 0 does
					resultType = types.String
				} else if isIndexStringLiteral {
					resultType = c.getPropertyTypeFromType(base, indexStringValue, false)
					if resultType == types.Never {
						// string has a number index signature: an unknown
						// key reads it implicitly as any (TS7015).
						if c.noImplicitAny {
							c.addErrorAtStart(node.Index, "TS7015", "Element implicitly has an 'any' type because index expression is not of type 'number'.")
						}
						resultType = types.Any
					}
				} else if c.rel.IsAssignable(indexType, types.String) || c.rel.IsAssignable(indexType, types.Symbol) {
					// String or Symbol index - accessing string properties (like Symbol.iterator)
					resultType = types.Any // String properties can have arbitrary types
					if c.noImplicitAny && indexType != types.Any && c.rel.IsAssignable(indexType, types.String) {
						c.addErrorAtStart(node.Index, "TS7015", "Element implicitly has an 'any' type because index expression is not of type 'number'.")
					}
				} else {
					c.addError(node.Index, fmt.Sprintf("string index must be of type number, string, or symbol, got %s", indexType.String()))
					resultType = types.Any
				}
			} else if isIndexStringLiteral {
				resultType = c.getPropertyTypeFromType(base, indexStringValue, false)
				if resultType == types.Never {
					c.addErrorWithCode(node.Index, errors.TS2339, fmt.Sprintf("Property '%s' does not exist on type '%s'.", indexStringValue, leftType.String()))
				}
			} else {
				c.reportNonIndexable(node, leftType)
			}

		case *types.TypeParameterType:
			if isIndexStringLiteral {
				if base.Parameter != nil && base.Parameter.Constraint != nil {
					resultType = c.getPropertyTypeFromType(base.Parameter.Constraint, indexStringValue, false)
				} else {
					resultType = c.getPropertyTypeFromType(types.NewObjectType(), indexStringValue, false)
					if resultType == types.Never {
						resultType = types.Any
					}
				}
				if resultType == types.Never {
					c.addErrorWithCode(node.Index, errors.TS2339, fmt.Sprintf("Property '%s' does not exist on type '%s'.", indexStringValue, leftType.String()))
				}
			} else if base.Parameter == nil || base.Parameter.Constraint == nil {
				resultType = types.Any
			} else {
				c.reportNonIndexable(node, leftType)
			}

		case *types.EnumType:
			// Handle index access on enum types (reverse mapping for numeric enums)
			// Check if this is a numeric index access
			if member, isMember := base.Members[indexStringValue]; isIndexStringLiteral && isMember {
				resultType = member.AsFresh() // E["a"] is E.a
			} else if c.rel.IsAssignable(indexType, types.Number) {
				// Allow reverse mapping for numeric indices (works for both numeric and heterogeneous enums)
				resultType = types.String // Reverse mapping returns string member name
				debugPrintf("// [Checker IndexExpr] Enum reverse mapping: %s[number] -> string\n", base.Name)
			} else if c.rel.IsAssignable(indexType, types.String) {
				// String index access - this is allowed but typically returns undefined for reverse mapping
				// For type checking purposes, we'll allow it as it could return string | undefined
				resultType = types.Any // In practice, this would be string | undefined
				debugPrintf("// [Checker IndexExpr] String index access on enum %s[string] -> any\n", base.Name)
			} else {
				// For other index types, this is an error
				c.addError(node.Index, fmt.Sprintf("enum %s can only be indexed with number or string, got %s", base.Name, indexType.String()))
			}

		case *types.InstantiatedType:
			// Handle instantiated generic types (like Generator<T, TReturn, TNext>)
			if base.Generic != nil && base.Generic.Body != nil {
				if baseObjectType, ok := base.Generic.Body.(*types.ObjectType); ok {
					// Check if this is a Generator type by looking for the next() method
					if _, hasNext := baseObjectType.Props()["next"]; hasNext {
						// This is likely a Generator or Iterator - allow Symbol indexing for Symbol.iterator
						if c.rel.IsAssignable(indexType, types.Symbol) {
							resultType = types.Any // Symbol.iterator returns the iterator itself
						} else if c.rel.IsAssignable(indexType, types.String) {
							resultType = types.Any // String properties allowed
						} else {
							c.addError(node.Index, fmt.Sprintf("generator/iterator index must be of type string or symbol, got %s", indexType.String()))
							resultType = types.Any
						}
					} else {
						// Generic object type - use general object indexing rules
						widenedIndexType := c.rel.GetWidenedType(indexType)
						if widenedIndexType == types.String || widenedIndexType == types.Number || widenedIndexType == types.Symbol || widenedIndexType == types.Any {
							resultType = types.Any
						} else {
							c.reportInvalidIndexType(node, indexType)
							resultType = types.Any
						}
					}
				} else {
					c.reportNonIndexable(node, leftType)
				}
			} else {
				c.reportNonIndexable(node, leftType)
			}

		default:
			c.reportNonIndexable(node, leftType)
		}
	}

	if indexKey := expressionToNarrowingKey(node); indexKey != "" {
		for env := c.env; env != nil; env = env.outer {
			if env.narrowings == nil {
				continue
			}
			if narrowedType, exists := env.narrowings[indexKey]; exists {
				if checkerDebug {
					debugPrintf("// [Checker IndexExpr] Using narrowed type for %s: %s\n", indexKey, narrowedType.String())
				}
				resultType = narrowedType
				break
			}
			if complementType, exists := env.narrowings[indexKey+"__complement"]; exists {
				if unionType, ok := resultType.(*types.UnionType); ok {
					if complementUnion, ok := complementType.(*types.UnionType); ok {
						for _, ct := range complementUnion.Types {
							if ut, ok := resultType.(*types.UnionType); ok {
								resultType = ut.RemoveType(ct)
							}
						}
					} else {
						resultType = unionType.RemoveType(complementType)
					}
					if checkerDebug {
						debugPrintf("// [Checker IndexExpr] Using complement narrowing for %s: %s\n", indexKey, resultType.String())
					}
				}
				break
			}
		}
	}

	// Set computed type on the IndexExpression node
	node.SetComputedType(resultType)
	if checkerDebug {
		debugPrintf("// [Checker IndexExpr] Computed type: %s\n", resultType.String())
	}
}

// checkOptionalChainingExpression handles optional chaining property access (e.g., obj?.prop)
func (c *Checker) checkOptionalChainingExpression(node *parser.OptionalChainingExpression) {
	c.visit(node.Object)
	defer c.withinChain(node.Object, node.Continuation)()
	// The access is typed as `obj.prop` on the non-nullish object.
	result, short := c.checkOptionalLink(node.Object.GetComputedType(), func(base *parser.ChainBase) parser.Expression {
		base.Receiver, base.Operand = node.Object, node.Object
		return &parser.MemberExpression{Token: node.Token, Object: base, Property: node.Property}
	})
	node.SetComputedType(c.checkOptionalContinuation(node.Continuation, result, short, node.Object, &parser.OptionalChainingExpression{Token: node.Token, Object: node.Object, Property: node.Property}))
}

// checkOptionalIndexExpression handles optional computed property access (e.g., obj?.[expr])
func (c *Checker) checkOptionalIndexExpression(node *parser.OptionalIndexExpression) {
	c.visit(node.Object)
	defer c.withinChain(node.Object, node.Index, node.Continuation)()
	// The access is typed as `obj[expr]` on the non-nullish object.
	result, short := c.checkOptionalLink(node.Object.GetComputedType(), func(base *parser.ChainBase) parser.Expression {
		base.Operand = node.Object
		return &parser.IndexExpression{Token: node.Token, Left: base, Index: node.Index}
	})
	node.SetComputedType(c.checkOptionalContinuation(node.Continuation, result, short, nil, &parser.OptionalIndexExpression{Token: node.Token, Object: node.Object, Index: node.Index}))
}

// checkOptionalCallExpression handles optional function calls (e.g., func?.())
func (c *Checker) checkOptionalCallExpression(node *parser.OptionalCallExpression) {
	c.visit(node.Function)
	defer c.withinChain(node.Function, append(slices.Clone(node.Arguments), node.Continuation)...)()
	var receiver parser.Expression
	switch fn := node.Function.(type) {
	case *parser.MemberExpression:
		receiver = fn.Object
	case *parser.OptionalChainingExpression:
		if fn.Continuation == nil {
			receiver = fn.Object
		}
	}
	// The call is typed as `func(args)` on the non-nullish callee.
	var call *parser.CallExpression
	defer func() { delete(c.returnContexts, call) }()
	result, short := c.checkOptionalLink(node.Function.GetComputedType(), func(base *parser.ChainBase) parser.Expression {
		base.Receiver = receiver
		call = &parser.CallExpression{Token: node.Token, Function: base, TypeArguments: node.TypeArguments, Arguments: node.Arguments}
		if expected := c.optionalCallContexts[node]; expected != nil {
			if c.returnContexts == nil {
				c.returnContexts = map[*parser.CallExpression]types.Type{}
			}
			c.returnContexts[call] = types.RemoveNullishTypes(expected)
		}
		return call
	})

	node.SetComputedType(c.checkOptionalContinuation(node.Continuation, result, short, nil, nil))
}

// reportFirstUnassignableArgument reports the first argument that does not
// fit its parameter in an inferred signature, where the parameter mentions no
// type parameter, or is a bare constrained one: an inference that violated the
// constraint has fallen back to it. Arguments from a spread on are not checked.
// FIXME: other parameters wait on inference matching tsc's.
func (c *Checker) reportFirstUnassignableArgument(args []parser.Expression, generic, sig *types.Signature) {
	for i, arg := range args {
		if i >= len(generic.ParameterTypes) {
			c.reportFirstUnassignableRestArgument(args[i:], generic, sig)
			return
		}
		if _, isSpread := arg.(*parser.SpreadElement); isSpread || i >= len(sig.ParameterTypes) {
			return
		}
		tp, bare := generic.ParameterTypes[i].(*types.TypeParameterType)
		closed := !bare && generic.ParameterTypes[i] != nil && !mentionsParameter(generic.ParameterTypes[i])
		if !closed && (!bare || tp.Parameter == nil || tp.Parameter.Constraint == nil) {
			continue
		}
		argType, paramType := arg.GetComputedType(), sig.ParameterTypes[i]
		if argType == nil || paramType == nil {
			continue
		}
		if i < len(sig.OptionalParams) && sig.OptionalParams[i] {
			paramType = types.NewUnionType(paramType, types.Undefined)
		}
		if closed {
			if !c.assignableToFresh(arg, argType, paramType) {
				c.reportNotAssignable(arg, arg, argType, paramType, headArgument)
				return
			}
			continue
		}
		if !c.isArgumentAssignableWithExpansion(argType, paramType) {
			c.reportNotAssignable(arg, arg, argType, paramType, headArgument)
			return
		}
	}
}

// reportFirstUnassignableRestArgument checks the arguments that fill a rest
// parameter whose element is a bare type parameter (`...s: T[]`) against the
// inferred element type; a spread argument contributes its element type.
func (c *Checker) reportFirstUnassignableRestArgument(args []parser.Expression, generic, sig *types.Signature) {
	genRest, ok := generic.RestParameterType.(*types.ArrayType)
	if !ok {
		return
	}
	if _, bare := genRest.ElementType.(*types.TypeParameterType); !bare {
		return
	}
	rest, ok := sig.RestParameterType.(*types.ArrayType)
	if !ok || rest.ElementType == nil {
		return
	}
	for _, arg := range args {
		var argType types.Type
		if spread, isSpread := arg.(*parser.SpreadElement); isSpread {
			if t := spread.Argument.GetComputedType(); t != nil {
				argType = c.getSpreadElementType(t)
			}
		} else {
			argType = arg.GetComputedType()
		}
		if argType == nil || argType == types.Any {
			continue
		}
		if !c.isArgumentAssignableWithExpansion(argType, rest.ElementType) {
			c.reportNotAssignable(arg, nil, argType, rest.ElementType, headArgument)
			return
		}
	}
}

// newThroughConstructSignatures checks `new C(...)` on a declared constructor
// type whose construct signatures are overloaded or generic, or on a class
// with overloaded constructors, as a call of those signatures: overload resolution and type argument
// inference are the call's (tsc's resolveNewExpression shares them).
func (c *Checker) newThroughConstructSignatures(node *parser.NewExpression, ctor types.Type) bool {
	var sigs []*types.Signature
	if u, isUnion := ctor.(*types.UnionType); isUnion {
		unionSigs, ok := c.unionSignatures(u, true)
		if !ok {
			return false
		}
		if len(unionSigs) == 0 {
			c.addErrorWithCode(node.Constructor, "TS2351", fmt.Sprintf("This expression is not constructable.\n  Each member of the union type '%s' has construct signatures, but none of those signatures are compatible with each other.", u.String()))
			for _, arg := range node.Arguments {
				c.visit(arg)
			}
			node.SetComputedType(types.Any)
			return true
		}
		sigs = unionSigs
	} else if overloads := overloadedConstructors(ctor); overloads != nil {
		sigs = overloads
	} else {
		obj, ok := ctor.(*types.ObjectType)
		if !ok || obj.ClassMeta != nil || len(obj.ConstructSigs()) == 0 {
			return false
		}
		sigs = obj.ConstructSigs()
		generic := false
		for _, sig := range sigs {
			if len(sig.TypeParameters) > 0 {
				generic = true
			}
		}
		if len(sigs) == 1 && !generic {
			return false
		}
	}
	callee := types.NewObjectType()
	callee.Materialize()
	callee.CallSignatures = sigs
	call := &parser.CallExpression{Token: node.Token, Function: node.Constructor, TypeArguments: node.TypeArguments, Arguments: node.Arguments}
	if obj, ok := ctor.(*types.ObjectType); ok && obj.ClassMeta != nil {
		call.TypeArguments = nil // the class is instantiated with them already
	}
	savedCallee, savedType := c.presetCallee, c.presetCalleeType
	c.presetCallee, c.presetCalleeType = node.Constructor, callee
	defer c.passNewContext(node, call)()
	c.checkCallExpression(call)
	c.presetCallee, c.presetCalleeType = savedCallee, savedType
	result := call.GetComputedType()
	if result == nil {
		result = types.Any
	}
	if g, ok := ctor.(*types.GenericType); ok {
		result = c.withoutOpenParameters(result, g)
	}
	node.SetComputedType(result)
	return true
}

// withoutOpenParameters is t, a new instance of the class g, with unknown (or
// the constraint) for each type parameter of g that nothing inferred.
func (c *Checker) withoutOpenParameters(t types.Type, g *types.GenericType) types.Type {
	var open map[string]types.Type
	for _, tp := range g.TypeParameters {
		if c.isTypeParameterInScope(tp) || !types.MentionsTypeParameter(t, tp) {
			continue
		}
		fill := c.uninferredType(tp, &types.Signature{TypeParameters: g.TypeParameters}, open)
		if fill == nil {
			fill = types.Any // constrained by parameters that are open too
		}
		if open == nil {
			open = map[string]types.Type{}
		}
		open[tp.Name] = fill
	}
	if open == nil {
		return t
	}
	return c.substituteTypes(t, open)
}

// hasAbstractConstructSignature is tsc's check before `new`: some construct
// signature of the callee (a union's combined ones) is abstract.
func (c *Checker) hasAbstractConstructSignature(t types.Type) bool {
	var sigs []*types.Signature
	switch ct := t.(type) {
	case *types.ObjectType:
		sigs = ct.ConstructSigs()
	case *types.GenericType:
		if body, ok := ct.Body.(*types.ObjectType); ok {
			sigs = body.ConstructSigs()
		}
	case *types.UnionType:
		sigs, _ = c.unionSignatures(ct, true)
	}
	for _, sig := range sigs {
		if sig.IsAbstract {
			return true
		}
	}
	return false
}

func (c *Checker) checkNewExpression(node *parser.NewExpression) {
	if checkerDebug {
		debugPrintf("// [Checker NewExpression] Checking new expression with %d type arguments\n", len(node.TypeArguments))
	}

	// Check the constructor expression
	c.visit(node.Constructor)
	constructorType := node.Constructor.GetComputedType()
	if constructorType == nil {
		constructorType = types.Any
	}
	// An intersection of constructors (a mixin application) constructs
	// through its members' signatures, mixin returns intersected in.
	if it, ok := types.GetEffectiveType(constructorType).(*types.IntersectionType); ok {
		if ctor := c.intersectionConstructor(it); ctor != nil {
			constructorType = ctor
		}
	}
	if checkerDebug {
		debugPrintf("// [Checker NewExpression] Constructor type: %T = %s\n", constructorType, constructorType.String())
	}

	// Handle generic constructor calls (e.g., new Container<number>(42))
	var explicitTypeArgs []types.Type
	if len(node.TypeArguments) > 0 {
		if checkerDebug {
			debugPrintf("// [Checker NewExpression] Processing %d type arguments\n", len(node.TypeArguments))
		}
		// Check type arguments - these are type annotations, not expressions
		typeArgs := make([]types.Type, len(node.TypeArguments))
		explicitTypeArgs = typeArgs
		for i, arg := range node.TypeArguments {
			// Don't call c.visit(arg) here - type arguments are not expressions
			typeArgs[i] = c.resolveTypeAnnotation(arg)
			if typeArgs[i] == nil {
				typeArgs[i] = types.Any
			}
			if checkerDebug {
				debugPrintf("// [Checker NewExpression] Type arg %d: %s\n", i, typeArgs[i].String())
			}
		}

		// If constructor is a generic type, instantiate it
		if genericType, ok := constructorType.(*types.GenericType); ok {
			if checkerDebug {
				debugPrintf("// [Checker NewExpression] Instantiating generic constructor '%s' with %d type args\n",
					genericType.Name, len(typeArgs))
			}
			instantiatedConstructorType := c.instantiateGenericType(genericType, typeArgs, node.TypeArguments)
			if checkerDebug {
				debugPrintf("// [Checker NewExpression] Instantiated constructor type: %T = %s\n",
					instantiatedConstructorType, instantiatedConstructorType.String())
			}
			constructorType = instantiatedConstructorType
		}
	}

	c.markContextuallyTypedArguments(node.Arguments, constructorType)

	// Check if trying to instantiate an abstract class
	if c.hasAbstractConstructSignature(constructorType) {
		c.addErrorWithCode(node, errors.TS2511, "Cannot create an instance of an abstract class.")
		for _, arg := range node.Arguments {
			c.visit(arg)
		}
		node.SetComputedType(types.Any)
		return
	}
	if ident, ok := node.Constructor.(*parser.Identifier); ok {
		if c.abstractClasses[ident.Value] {
			c.addErrorWithCode(node, errors.TS2511, "Cannot create an instance of an abstract class.")
			node.SetComputedType(types.Any)
			return
		}
	}

	if !c.checkConstructorVisibility(node, constructorType) {
		// The call is in error, and any (tsc's resolveErrorCall).
		for _, arg := range node.Arguments {
			c.visit(arg)
		}
		node.SetComputedType(types.Any)
		return
	}

	written := node.Arguments
	node.Arguments = c.effectiveArguments(written)
	defer func() { node.Arguments = written }()
	if c.newThroughConstructSignatures(node, constructorType) {
		return
	}

	// Check if constructor is a generic type without explicit type arguments
	if genericType, ok := constructorType.(*types.GenericType); ok && len(node.TypeArguments) == 0 {
		debugPrintf("// [Checker NewExpression] Generic constructor without type arguments, attempting inference\n")

		// Check arguments to get their types
		var argTypes []types.Type
		c.visitCollectionArguments(node, constructorType, explicitTypeArgs)
		for _, arg := range node.Arguments {
			argType := arg.GetComputedType()
			if argType == nil {
				argType = types.Any
			}
			argTypes = append(argTypes, argType)
		}

		// Get the constructor signature from the generic type's body
		if bodyObjType, ok := genericType.Body.(*types.ObjectType); ok && len(bodyObjType.ConstructSigs()) > 0 {
			constructorSig := bodyObjType.ConstructSigs()[0]
			if len(bodyObjType.ConstructSigs()) == 1 {
				c.reportConstructArity(node, constructorSig)
			} else {
				c.checkOverloadedConstructArity(node, bodyObjType.ConstructSigs())
			}

			// Check if this is a generic signature
			if c.isGenericSignature(constructorSig) {
				debugPrintf("// [Checker NewExpression] Attempting type inference for generic constructor\n")

				// Create a pseudo CallExpression for the inference function
				pseudoCall := &parser.CallExpression{
					Arguments: node.Arguments,
				}

				// Infer type parameters
				drop := c.passNewContext(node, pseudoCall)
				ownSig := *constructorSig
				ownSig.TypeParameters = genericType.TypeParameters
				inferredSig := c.inferGenericFunctionCall(pseudoCall, &ownSig)
				drop()
				if inferredSig != nil {
					debugPrintf("// [Checker NewExpression] Type inference successful\n")
					c.reportFirstUnassignableArgument(node.Arguments, constructorSig, inferredSig)

					// Extract inferred type parameters from the signature
					// For now, we'll use a simple approach: collect all TypeParameterType replacements
					typeArgs := c.extractInferredTypeArguments(genericType, constructorSig, inferredSig)

					if len(typeArgs) > 0 {
						// Instantiate the generic type with inferred arguments
						instantiatedConstructorType := c.instantiateGenericType(genericType, typeArgs, nil)
						constructorType = instantiatedConstructorType
						if checkerDebug {
							debugPrintf("// [Checker NewExpression] Instantiated constructor with inferred types: %s\n", constructorType.String())
						}
					}
				} else {
					debugPrintf("// [Checker NewExpression] Type inference failed\n")
				}
			}
		}
		// Nothing to infer from (`new TRPCBuilder()`): the type parameters
		// take their defaults or constraints.
		if constructorType == types.Type(genericType) && len(genericType.TypeParameters) > 0 {
			constructorType = c.instantiateGenericType(genericType, c.fillTypeArguments(genericType.TypeParameters, nil), nil)
		}
	} else {
		// Check arguments with proper validation
		// First, try to get the constructor signature to validate arguments
		var constructorSig *types.Signature
		if objType, ok := constructorType.(*types.ObjectType); ok && len(objType.ConstructSigs()) > 0 {
			// For now, only validate if there's a single constructor signature
			// TODO: Implement overload resolution for constructors
			if len(objType.ConstructSigs()) == 1 {
				constructorSig = objType.ConstructSigs()[0]
			} else {
				c.checkOverloadedConstructArity(node, objType.ConstructSigs())
			}
		}

		if constructorSig != nil {
			if checkerDebug {
				debugPrintf("// [Checker NewExpression] Got constructor signature: IsVariadic=%v, RestParamType=%v, Params=%d\n",
					constructorSig.IsVariadic, constructorSig.RestParameterType, len(constructorSig.ParameterTypes))
			}

			// Validate spread arguments first
			hasSpreadErrors := c.reportSpreadArity(node.Arguments, constructorSig)
			for _, arg := range node.Arguments {
				if spreadElement, isSpread := arg.(*parser.SpreadElement); isSpread {
					if !c.validateSpreadArgument(spreadElement) {
						hasSpreadErrors = true
					}
				}
			}

			if !hasSpreadErrors {
				// Calculate effective argument count, expanding spread elements
				actualArgCount := c.calculateEffectiveArgCount(node.Arguments)
				skipArityCheck := actualArgCount == -1 // -1 signals unknown length arrays in spreads

				if constructorSig.IsVariadic {
					debugPrintf("// [Checker NewExpression] Taking VARIADIC branch\n")
					// Variadic constructor
					minExpectedArgs := len(constructorSig.ParameterTypes)
					if len(constructorSig.OptionalParams) == len(constructorSig.ParameterTypes) {
						for i := len(constructorSig.ParameterTypes) - 1; i >= 0; i-- {
							if constructorSig.OptionalParams[i] {
								minExpectedArgs--
							} else {
								break
							}
						}
					}
					// Trailing parameters that accept void may be omitted.
					for minExpectedArgs > 0 && types.AcceptsVoid(constructorSig.ParameterTypes[minExpectedArgs-1]) {
						minExpectedArgs--
					}

					if !skipArityCheck && actualArgCount < minExpectedArgs {
						c.addErrorAtCallee(node, errors.TS2555, fmt.Sprintf("Expected at least %d arguments, but got %d.", minExpectedArgs, actualArgCount))
					} else {
						// Check fixed arguments
						fixedArgsOk := c.checkFixedArgumentsWithSpread(node.Arguments, constructorSig.ParameterTypes, constructorSig.IsVariadic, constructorSig.OptionalParams)

						// Check variadic arguments
						if fixedArgsOk && constructorSig.RestParameterType != nil {
							arrayType, isArray := constructorSig.RestParameterType.(*types.ArrayType)
							if !isArray {
								c.visitRemainingArguments(node.Arguments, len(constructorSig.ParameterTypes))
							} else {
								variadicElementType := arrayType.ElementType
								if variadicElementType == nil {
									variadicElementType = types.Any
								}
								// Check remaining arguments against the element type
								for i := len(constructorSig.ParameterTypes); i < len(node.Arguments); i++ {
									argNode := node.Arguments[i]

									if spreadElement, isSpread := argNode.(*parser.SpreadElement); isSpread {
										if !c.validateSpreadArgument(spreadElement) {
											continue
										}

										c.visit(spreadElement.Argument)
										argType := spreadElement.Argument.GetComputedType()
										if argType == nil {
											continue
										}

										if c.isSpreadableIterableType(argType) {
											spreadElementType := c.getSpreadElementType(argType)
											if !c.rel.IsAssignable(spreadElementType, variadicElementType) {
												c.addErrorWithCode(spreadElement, errors.TS2345, c.argumentNotAssignableMessage(spreadElementType, variadicElementType))
											}
											continue
										}
										if !c.rel.IsAssignable(argType, constructorSig.RestParameterType) {
											c.addErrorWithCode(spreadElement, errors.TS2345, c.argumentNotAssignableMessage(argType, constructorSig.RestParameterType))
										}
									} else {
										c.visitWithContext(argNode, &ContextualType{
											ExpectedType: variadicElementType,
											IsContextual: true,
										})

										argType := argNode.GetComputedType()
										if argType == nil {
											continue
										}

										if !c.assignableToFresh(argNode, argType, variadicElementType) {
											c.reportRestArgument(argNode, argType, variadicElementType)
										}
									}
								}
							}
						}
					}
				} else {
					debugPrintf("// [Checker NewExpression] Taking NON-VARIADIC branch\n")
					// Non-variadic constructor
					expectedArgCount := len(constructorSig.ParameterTypes)
					minRequiredArgs := expectedArgCount
					if len(constructorSig.OptionalParams) == expectedArgCount {
						for i := expectedArgCount - 1; i >= 0; i-- {
							if constructorSig.OptionalParams[i] {
								minRequiredArgs--
							} else {
								break
							}
						}
					}
					// Trailing parameters that accept void may be omitted.
					for minRequiredArgs > 0 && types.AcceptsVoid(constructorSig.ParameterTypes[minRequiredArgs-1]) {
						minRequiredArgs--
					}

					if !skipArityCheck && actualArgCount < minRequiredArgs {
						c.reportArity(node, node.Arguments, minRequiredArgs, expectedArgCount, actualArgCount)
					} else if !skipArityCheck && actualArgCount > expectedArgCount {
						c.reportArity(node, node.Arguments, minRequiredArgs, expectedArgCount, actualArgCount)
					} else {
						c.checkFixedArgumentsWithSpread(node.Arguments, constructorSig.ParameterTypes, constructorSig.IsVariadic, constructorSig.OptionalParams)
					}
				}
			}
		} else {
			// No constructor signature - just visit args
			c.visitCollectionArguments(node, constructorType, explicitTypeArgs)
		}
	}

	c.skipArgContexts = nil

	// Determine the result type based on the constructor type (unified ObjectType system)
	var resultType types.Type
	if inst := c.builtinGenericCtorResult(constructorType, explicitTypeArgs, node.Arguments); inst != nil {
		resultType = inst
	} else if objType, ok := constructorType.(*types.ObjectType); ok {
		// For unified ObjectType constructors, check if they have constructor signatures
		if len(objType.ConstructSigs()) > 0 {
			// Use the first constructor signature's return type
			resultType = objType.ConstructSigs()[0].ReturnType
		} else {
			// Callable object but no constructor signatures - return any (matches TypeScript behavior)
			resultType = types.Any
			if jc := c.jsCtorFor(node.Constructor); jc != nil {
				resultType = jc.inst
			} else {
				c.checkNewOnCallSignature(node, objType)
			}
		}
	} else if genericType, ok := constructorType.(*types.GenericType); ok {
		// Handle GenericType constructors by checking their body for constructor signatures
		if bodyObjType, bodyOk := genericType.Body.(*types.ObjectType); bodyOk && len(bodyObjType.ConstructSigs()) > 0 {
			// Use the first constructor signature's return type
			resultType = bodyObjType.ConstructSigs()[0].ReturnType
			if checkerDebug {
				debugPrintf("// [Checker NewExpression] GenericType constructor result: %s\n", resultType.String())
			}
		} else {
			// Generic type without constructor signatures - return any
			resultType = types.Any
		}
	} else if forwardRef, ok := constructorType.(*types.ForwardReferenceType); ok {
		// Handle forward reference to class being defined (e.g., new Test() within Test class methods)
		debugPrintf("// [Checker NewExpression] ForwardReferenceType constructor: %s\n", forwardRef.ClassName)

		// Try to resolve the forward reference to get the actual constructor type
		if actualType, _, found := c.env.Resolve(forwardRef.ClassName); found {
			if checkerDebug {
				debugPrintf("// [Checker NewExpression] Resolved forward reference to: %T = %s\n", actualType, actualType.String())
			}
			if objType, objOk := actualType.(*types.ObjectType); objOk && len(objType.ConstructSigs()) > 0 {
				resultType = objType.ConstructSigs()[0].ReturnType
			} else {
				resultType = c.instanceBeingDeclared(forwardRef)
			}
		} else {
			// If can't resolve, return the forward reference as result type
			resultType = forwardRef
		}
	} else if constructorType == types.Any {
		// If constructor type is Any, result is also Any
		resultType = types.Any
	} else {
		// Invalid constructor type. Only types we can judge are reported:
		// intersections of constructor types (mixins) and other deferred types
		// are given the benefit of the doubt.
		if c.isDefinitelyNotConstructor(constructorType) && !c.isUntypedCallTarget(constructorType) {
			c.addErrorWithCode(leftmostExpression(node.Constructor), errors.TS2351, "This expression is not constructable.")
		}
		resultType = types.Any
	}

	node.SetComputedType(resultType)
}

// instanceBeingDeclared is the type of `new C()` in a field initializer of C:
// the instance type that is being filled, or ref where C is generic.
func (c *Checker) instanceBeingDeclared(ref *types.ForwardReferenceType) types.Type {
	if t, ok := c.env.ResolveType(ref.ClassName); ok && len(ref.TypeParameters) == 0 {
		if inst, ok := t.(*types.ObjectType); ok && inst.IsClassInstance() {
			return inst
		}
	}
	return ref
}

// checkTypeofExpression checks the type of a typeof expression.
// This handles TypeScript's typeof operator, which returns a string literal
// like "string", "number", "boolean", "undefined", "object", or "function".
func (c *Checker) checkTypeofExpression(node *parser.TypeofExpression) {
	// Special case: typeof with undefined identifier should not error
	// Per ECMAScript spec, typeof is the only operator that doesn't throw ReferenceError for undefined variables
	if ident, ok := node.Operand.(*parser.Identifier); ok {
		// Check if identifier exists
		// Special handling: 'arguments' is available in function scope but may not be in env yet
		_, _, found := c.env.Resolve(ident.Value)
		if !found && ident.Value != "arguments" {
			// Identifier doesn't exist (and it's not 'arguments'): the result is
			// "undefined" here, but tsc types it like any typeof.
			node.SetComputedType(types.TypeofResultType)
			node.Operand.SetComputedType(types.Any) // Set operand type to Any to avoid errors
			return
		}
	}

	// Visit the operand first to ensure it has a computed type
	c.visit(node.Operand)

	if node.Operand.GetComputedType() == nil {
		node.Operand.SetComputedType(types.Any)
	}

	// Whatever the operand is known to be, the result is the union of all
	// possible typeof results, as in tsc.
	node.SetComputedType(types.TypeofResultType)
}

// checkTypeAssertionExpression handles type assertion expressions (value as Type)
func (c *Checker) checkTypeAssertionExpression(node *parser.TypeAssertionExpression) {
	if node.Token.Literal == "as" {
		c.checkDuplicateTypeAssertionProperties(node.TargetType)
	}

	if isConstAssertionTarget(node.TargetType) {
		c.visit(node.Expression)
		node.SetComputedType(c.constAssertionType(node.Expression, nil))
		return
	}

	// The target type is the contextual type of the expression.
	targetType := c.resolveTypeAnnotation(node.TargetType)
	if targetType == nil {
		// resolveTypeAnnotation has already reported why the target is unusable.
		c.visit(node.Expression)
		node.SetComputedType(types.Any)
		return
	}
	c.markAssertedArrows(node.Expression)
	c.visitWithContext(node.Expression, &ContextualType{ExpectedType: targetType, IsContextual: true, Asserted: true})
	sourceType := node.Expression.GetComputedType()
	if sourceType == nil {
		sourceType = types.Any
	}

	// Validate the type assertion according to TypeScript rules
	if !c.isValidTypeAssertion(sourceType, targetType) {
		var errNode parser.Node = node
		if node.Token.Literal == "as" && node.Expression != nil {
			errNode = node.Expression
		}
		c.addErrorAtStart(errNode, errors.TS2352, fmt.Sprintf("Conversion of type '%s' to type '%s' may be a mistake because neither type sufficiently overlaps with the other. If this was intentional, convert the expression to 'unknown' first.",
			sourceType.String(), targetType.String()))
	}

	// The result type is always the target type
	node.SetComputedType(targetType)
}

func (c *Checker) markUncheckedArrow(af *parser.ArrowFunctionLiteral) {
	if c.uncheckedArrows == nil {
		c.uncheckedArrows = map[*parser.ArrowFunctionLiteral]bool{}
	}
	c.uncheckedArrows[af] = true
}

// markAssertedArrows marks the arrows of an asserted expression that its
// target type contextually types: an assertion compares whole types and
// never reports on an arrow's body.
func (c *Checker) markAssertedArrows(e parser.Expression) {
	switch n := e.(type) {
	case *parser.ArrowFunctionLiteral:
		c.markUncheckedArrow(n)
	case *parser.ArrayLiteral:
		for _, el := range n.Elements {
			c.markAssertedArrows(el)
		}
	case *parser.ObjectLiteral:
		for _, prop := range n.Properties {
			c.markAssertedArrows(prop.Value)
		}
	case *parser.TernaryExpression:
		c.markAssertedArrows(n.Consequence)
		c.markAssertedArrows(n.Alternative)
	}
}

func (c *Checker) checkDuplicateTypeAssertionProperties(targetType parser.Expression) {
	if objectType, ok := targetType.(*parser.ObjectTypeExpression); ok {
		c.checkDuplicateTypeLiteralMembers(objectType)
	}
}

// checkDuplicateTypeLiteralMembers reports TS2300 on every declaration of a
// property a type literal declares more than once (method signatures are
// overloads). Numeric names are compared by value.
func (c *Checker) checkDuplicateTypeLiteralMembers(objectType *parser.ObjectTypeExpression) {
	if c.checkedTypeLiterals == nil {
		c.checkedTypeLiterals = make(map[*parser.ObjectTypeExpression]bool)
	}
	if c.checkedTypeLiterals[objectType] {
		return
	}
	c.checkedTypeLiterals[objectType] = true

	isMethod := func(t parser.Expression) bool {
		fn, ok := t.(*parser.FunctionTypeExpression)
		return ok && fn.IsMethodSignature
	}
	seen := make(map[string]*parser.ObjectTypeProperty)
	reported := make(map[string]bool)
	for _, prop := range objectType.Properties {
		if prop.IsComputedProperty && prop.ComputedName != nil && isNonBindableDynamicName(prop.ComputedName) {
			c.addErrorAtStart(prop.ComputedName, errors.TS1170, "A computed property name in a type literal must refer to an expression whose type is a literal type or a 'unique symbol' type.")
		}
		if prop.Name == nil || prop.IsCallSignature || prop.IsConstructSignature || prop.IsIndexSignature {
			continue
		}
		name := prop.Name.Value
		if prop.Name.Token != nil && prop.Name.Token.Type == lexer.NUMBER {
			name = parser.CanonicalNumericName(name)
		}
		first, exists := seen[name]
		if !exists {
			seen[name] = prop
			continue
		}
		if isMethod(first.Type) && isMethod(prop.Type) {
			continue
		}
		msg := fmt.Sprintf("Duplicate identifier '%s'.", name)
		// Every occurrence is flagged, the first one once.
		if !reported[name] {
			c.addErrorWithCode(first.Name, errors.TS2300, msg)
			reported[name] = true
		}
		c.addErrorWithCode(prop.Name, errors.TS2300, msg)
	}
}

// checkSatisfiesExpression handles satisfies expressions (value satisfies Type)
func (c *Checker) checkSatisfiesExpression(node *parser.SatisfiesExpression) {
	// Resolve the target type first: it is the contextual type of the expression
	targetType := c.resolveTypeAnnotation(node.TargetType)
	if targetType == nil {
		c.visit(node.Expression)
		c.addError(node.TargetType, "invalid type in satisfies expression")
		node.SetComputedType(types.Any)
		return
	}

	// Visit the expression being validated, contextually typed by the target
	c.visitWithContext(node.Expression, &ContextualType{ExpectedType: targetType, IsContextual: true})
	sourceType := node.Expression.GetComputedType()
	if sourceType == nil {
		sourceType = types.Any
	}

	// `e satisfies T` relates the (fresh) expression type to T: elaboration
	// reports on the offending property or element, excess properties are
	// TS2353, and otherwise the head message is TS1360.
	if !c.assignableToFresh(node.Expression, sourceType, targetType) {
		c.reportNotAssignable(node.Expression, node.Expression, sourceType, targetType, headSatisfies)
	}

	// The result type is the ORIGINAL expression type, NOT the target type
	// This is the key difference from type assertions. The literals the
	// target asks for stay: `{ method: "GET" } satisfies Request`.
	if _, isObject := sourceType.(*types.ObjectType); isObject {
		sourceType = c.keepContextLiterals(sourceType, targetType, 0)
	}
	node.SetComputedType(sourceType)
}

// checkNonNullExpression handles non-null assertion expressions (x!)
// This removes null and undefined from the type
func (c *Checker) checkNonNullExpression(node *parser.NonNullExpression) {
	// Visit the expression being asserted
	c.visit(node.Expression)
	sourceType := node.Expression.GetComputedType()
	if sourceType == nil {
		sourceType = types.Any
	}

	// Remove null and undefined from the type
	resultType := types.RemoveNullUndefined(sourceType)
	if access := accessIn(sourceType); access != nil {
		known := c.exposedElement(sourceType)
		if rest := types.RemoveNullUndefined(known); !rest.Equals(known) {
			resultType = types.NewIntersectionType(access, rest)
		}
	}
	node.SetComputedType(resultType)
}

// checkObjectLiteralSatisfies performs strict checking for object literals in satisfies expressions
func (c *Checker) checkObjectLiteralSatisfies(objectLit *parser.ObjectLiteral, targetType types.Type, satisfiesNode *parser.SatisfiesExpression) {
	sourceType := objectLit.GetComputedType()
	if sourceType == nil {
		return
	}

	// First check if the source type is assignable to the target type
	if !c.rel.IsAssignable(sourceType, targetType) {
		c.addErrorWithCode(satisfiesNode.Expression, errors.TS1360, fmt.Sprintf("Type '%s' does not satisfy the expected type '%s'.",
			c.rel.GetWidenedType(sourceType).String(), targetType.String()))
		return
	}

	// For object literals with satisfies, we need to check for excess properties
	// This is stricter than regular assignment
	sourceObjType, sourceIsObj := sourceType.(*types.ObjectType)
	targetObjType, targetIsObj := targetType.(*types.ObjectType)

	if sourceIsObj && targetIsObj {
		// Check for excess properties in the source object literal
		for propName := range sourceObjType.Props() {
			if _, exists := targetObjType.Props()[propName]; !exists {
				// This is an excess property - satisfies should reject it
				c.addError(satisfiesNode, fmt.Sprintf("Object literal may only specify known properties, and '%s' does not exist in type '%s'",
					propName, targetType.String()))
			}
		}
	}
}

// isValidTypeAssertion checks if a type assertion is valid according to TypeScript rules
func (c *Checker) isValidTypeAssertion(sourceType, targetType types.Type) bool {
	// Allow any assertion involving 'any' or 'unknown'
	if sourceType == types.Any || sourceType == types.Unknown ||
		targetType == types.Any || targetType == types.Unknown {
		return true
	}

	// checkAssertionDeferred: with the source's literal types replaced by
	// their base types, the assertion is fine when the target is comparable
	// to the source or the source is comparable to the target.
	sourceBase := c.baseTypeOfLiterals(sourceType)
	sourceBase = c.resolveStructural(sourceBase)
	targetType = c.resolveStructural(targetType)
	if c.rel.IsComparable(targetType, sourceBase) || c.rel.IsComparable(sourceBase, targetType) {
		return true
	}
	return false
}

// baseTypeOfLiterals replaces literal types (including those inside unions)
// by their primitive base types.
func (c *Checker) baseTypeOfLiterals(t types.Type) types.Type {
	if u, ok := t.(*types.UnionType); ok {
		members := make([]types.Type, len(u.Types))
		for i, m := range u.Types {
			members[i] = c.baseTypeOfLiterals(m)
		}
		return types.NewUnionType(members...)
	}
	// GetWidenedType would widen a type parameter to its constraint.
	if _, ok := t.(*types.TypeParameterType); ok {
		return t
	}
	return c.rel.GetWidenedType(t)
}

// isPrimitiveType checks if a type is a primitive type
func (c *Checker) isPrimitiveType(t types.Type) bool {
	return t == types.String || t == types.Number || t == types.Boolean ||
		t == types.Null || t == types.Undefined
}

// checkInOperator handles type checking for the 'in' operator ("prop" in obj)
func (c *Checker) checkInOperator(leftType, rightType types.Type, node *parser.InfixExpression) {
	// tsc's checkInExpression: the key must be assignable to
	// string | number | symbol and the object to object (TS2322 each). A
	// private name on the left is checked as a property access instead.
	if _, isPrivate := node.Left.(*parser.PrivateIdentifier); !isPrivate && leftType != nil {
		if c.checkNullishOperand(node.Left) {
			leftType = types.Never
		}
		keyType := types.NewUnionType(types.String, types.Number, types.Symbol)
		if !c.rel.IsAssignable(leftType, keyType) {
			c.addErrorWithCode(node.Left, errors.TS2322, fmt.Sprintf("Type '%s' is not assignable to type 'string | number | symbol'.", leftType.String()))
		}
	}
	if rightType != nil {
		if c.checkNullishOperand(node.Right) {
			rightType = types.Never
		}
		if !c.rel.IsAssignable(rightType, types.NonPrimitive) {
			c.addErrorWithCode(node.Right, errors.TS2322, fmt.Sprintf("Type '%s' is not assignable to type 'object'.", rightType.String()))
		}
	}
}

// isStringOrNumberLiteralType checks if a type is a string or number literal type
func (c *Checker) isStringOrNumberLiteralType(t types.Type) bool {
	// Check for literal types (e.g., "hello", 42)
	if lit, ok := t.(*types.LiteralType); ok {
		// Determine the base type from the literal value
		valueType := lit.Value.Type()
		return valueType == vm.TypeString || valueType == vm.TypeFloatNumber || valueType == vm.TypeIntegerNumber
	}
	return false
}

// isObjectType checks if a type represents an object (not primitive)
func (c *Checker) isObjectType(t types.Type) bool {
	switch typ := t.(type) {
	case *types.ObjectType, *types.ArrayType:
		return true
	case *types.UnionType:
		// For union types with the 'in' operator, we should allow it if ANY member is an object
		// because at runtime, the 'in' check will only happen on the actual object members
		for _, memberType := range typ.Types {
			if c.isObjectType(memberType) {
				return true
			}
		}
		return false
	case *types.TypeParameterType:
		// Type parameters could be objects, allow them (this might need refinement)
		return true
	default:
		// RegExp is a real ordinary object at runtime, but the checker
		// models it as a distinct *types.Primitive marker (see
		// pkg/types/primitive.go) rather than an *types.ObjectType, so it
		// needs its own case here - otherwise `"test" in /x/` was rejected
		// at check time before the 'in' operator's own object-ness fix in
		// the VM (OpIn, pkg/vm/vm.go) ever ran.
		return t == types.Any || t == types.RegExp || t == types.NonPrimitive
	}
}

// hasSymbolHasInstance reports whether t has a [Symbol.hasInstance] member
// (every member of a union, some member of an intersection).
func hasSymbolHasInstance(t types.Type) bool {
	switch tt := t.(type) {
	case *types.ObjectType:
		_, has := tt.EffectiveProperty("@@symbol:hasInstance")
		return has
	case *types.UnionType:
		for _, m := range tt.Types {
			if !hasSymbolHasInstance(m) {
				return false
			}
		}
		return len(tt.Types) > 0
	case *types.IntersectionType:
		for _, m := range tt.Types {
			if hasSymbolHasInstance(m) {
				return true
			}
		}
	}
	return false
}

// checkInstanceofOperator checks the instanceof operator usage
func (c *Checker) checkInstanceofOperator(leftType, rightType types.Type, node *parser.InfixExpression) {
	// TS2358: the left operand must be `any`, an object type or a type
	// parameter - a primitive can never be an instance of anything.
	if leftType != nil && c.isPrimitiveOperandType(leftType) {
		c.addErrorWithCode(node.Left, errors.TS2358, "The left-hand side of an 'instanceof' expression must be of type 'any', an object type or a type parameter.")
	}

	// Right operand must be a constructor function, or have a
	// [Symbol.hasInstance] method.
	if hasSymbolHasInstance(rightType) {
		return
	}
	if rightType != types.Any && c.isDefinitelyNotConstructor(rightType) && !c.isUntypedCallTarget(rightType) {
		c.addErrorWithCode(node.Right, errors.TS2359, "The right-hand side of an 'instanceof' expression must be either of type 'any', a class, function, or other type assignable to the 'Function' interface type, or an object type with a 'Symbol.hasInstance' method.")
	}
}

// isConstructorType checks if a type represents a constructor function
// isDefinitelyNotConstructor reports whether t certainly has no call or
// construct signature and cannot be a Function subtype: primitives, literals
// and plain object types. Anything we cannot judge answers false.
func (c *Checker) isDefinitelyNotConstructor(t types.Type) bool {
	switch tt := types.GetEffectiveType(t).(type) {
	case *types.Primitive:
		switch tt {
		case types.String, types.Number, types.Boolean, types.BigInt, types.Symbol, types.Null, types.Undefined, types.Void:
			return true
		}
		return false
	case *types.LiteralType:
		return true
	case *types.ObjectType:
		return !tt.IsCallable() && len(tt.ConstructSigs()) == 0 && len(tt.Bases()) == 0 && tt.ClassMeta == nil
	case *types.UnionType:
		for _, member := range tt.Types {
			if !c.isDefinitelyNotConstructor(member) {
				return false
			}
		}
		return true
	}
	return false
}

func (c *Checker) isConstructorType(t types.Type) bool {
	if objType, ok := t.(*types.ObjectType); ok {
		return objType.IsCallable() || len(objType.ConstructSigs()) > 0
	}
	return false
}

// tryGetConstantStringValue attempts to resolve an identifier to a constant string value
func (c *Checker) tryGetConstantStringValue(ident *parser.Identifier) string {
	// TODO: Implement proper constant value tracking
	// For now, this is a placeholder that returns empty string
	// In a full implementation, we'd track constant assignments and evaluate them
	return ""
}

// instantiateGenericMethod instantiates a generic method with concrete type arguments
func (c *Checker) instantiateGenericMethod(methodType types.Type, elementType types.Type) types.Type {
	// If the method type is a generic type, instantiate it with the element type
	if genericType, ok := methodType.(*types.GenericType); ok {
		instantiated := &types.InstantiatedType{
			Generic:       genericType,
			TypeArguments: []types.Type{elementType},
		}
		return instantiated.Substitute()
	}

	// If it's not generic, return as-is
	return methodType
}

// checkYieldExpression handles type checking for yield expressions in generator functions
// yieldResultType is the value a plain `yield` evaluates to: the TNext of
// the generator's annotated return type, or any without one.
func (c *Checker) yieldResultType() types.Type {
	annotation := c.currentGeneratorAnnotation
	if annotation == nil {
		annotation = c.currentExpectedReturnType
	}
	switch name, args := generatorTypeArgs(annotation); name {
	case "Generator", "AsyncGenerator", "Iterator", "AsyncIterator":
		if len(args) >= 3 && args[2] != nil {
			return args[2]
		}
	}
	if next := generatorContext(c.currentGeneratorContext, c.inAsyncFunction, 2); next != nil {
		return next
	}
	return types.Any
}

// declaredYieldType is the yield type of the enclosing generator's return
// annotation (Generator<Y, R, N>, Iterable<Y>, ...), or nil when there is
// none or it is not one we model.
func (c *Checker) declaredYieldType() types.Type {
	name, args := generatorTypeArgs(c.currentGeneratorAnnotation)
	if len(args) == 0 {
		return nil
	}
	switch name {
	case "Generator", "AsyncGenerator", "Iterator", "AsyncIterator", "Iterable", "AsyncIterable",
		"IterableIterator", "AsyncIterableIterator", "IteratorObject":
		if y := args[0]; y != nil && y != types.Any {
			return y
		}
	}
	return nil
}

func (c *Checker) checkYieldExpression(node *parser.YieldExpression) {
	if c.noImplicitAny && node.Value != nil {
		c.markFunctionsUnder(node.Value, 0) // typed by the generator's contextual yield type
	}
	// Outside a generator body the parser has already reported TS1163. tsc's
	// checkYieldExpression then returns any without checking the operand; we
	// still check it (an unknown name there is a real bug) unless in tsc mode.
	if !c.inGeneratorFunction && !c.beyondTsc() {
		node.SetComputedType(types.Any)
		return
	}
	c.checkImplicitAnyYield(node)

	// 1. Check the yielded value (if present)
	var yieldedType types.Type = types.Undefined
	declaredYield := c.declaredYieldType()
	if node.Value != nil {
		yieldContext := c.contextualYieldType()
		if yieldContext != nil && !node.Delegate {
			c.visitWithContext(node.Value, &ContextualType{ExpectedType: yieldContext, IsContextual: true})
		} else {
			c.visit(node.Value)
		}
		valueType := node.Value.GetComputedType()
		if valueType == nil {
			valueType = types.Any
		}

		if node.Delegate {
			// yield* delegation - the value must be iterable
			// Per TypeScript: any is always accepted for yield*
			if valueType == types.Any {
				yieldedType = types.Any
				goto setYieldedType
			}

			// An async generator also delegates to async iterables.
			if c.inAsyncFunction {
				y, ok := c.asyncIterationYieldType(valueType)
				if !ok {
					y, ok = c.mixedIterationYieldType(valueType)
				}
				if ok {
					yieldedType = y
					goto setYieldedType
				}
			}

			// Check if the value has Symbol.iterator method
			// Check if the type has Symbol.iterator property
			if checkerDebug {
				debugPrintf("// [Checker yield*] Checking if valueType %T (%s) is iterable\n", valueType, valueType.String())
			}

			// Special case: if the value comes from a generator function call, assume it's iterable
			// This handles cases where generator functions haven't been fully resolved yet in multi-pass checking
			if callExpr, ok := node.Value.(*parser.CallExpression); ok {
				if ident, ok := callExpr.Function.(*parser.Identifier); ok {
					// Check if this identifier refers to a generator function
					// Look for the function declaration in the checker's state
					if c.generatorFunctions[ident.Value] {
						debugPrintf("// [Checker yield*] Detected generator function call, assuming iterable\n")
						yieldedType = types.Any // Safe fallback
						goto setYieldedType
					}
				}
			}

			// Resolve Symbol.iterator via computed path; avoid stringizing here
			iteratorMethodType := c.getPropertyTypeFromType(valueType, "__COMPUTED_PROPERTY__", false)
			if checkerDebug {
				debugPrintf("// [Checker yield*] Symbol.iterator method type: %T (%s)\n", iteratorMethodType,
					func() string {
						if iteratorMethodType != nil {
							return iteratorMethodType.String()
						} else {
							return "nil"
						}
					}())
			}

			if iteratorMethodType != nil && iteratorMethodType != types.Never {
				// The value has Symbol.iterator - it's iterable
				// Check if it's a function that returns an Iterator<T>
				if genericType, ok := iteratorMethodType.(*types.GenericType); ok {
					// It's a generic method - we need to instantiate it for the array element type
					// For arrays, instantiate with the element type
					if arrayType, ok := valueType.(*types.ArrayType); ok {
						instantiated := &types.InstantiatedType{
							Generic:       genericType,
							TypeArguments: []types.Type{arrayType.ElementType},
						}
						iteratorMethodType = instantiated.Substitute()
					}
				}

				if objType, ok := iteratorMethodType.(*types.ObjectType); ok && len(objType.CallSigs()) > 0 {
					// Extract the return type of Symbol.iterator method
					signature := objType.CallSigs()[0]
					returnType := signature.ReturnType

					// The return type should be Iterator<T>
					// Try to extract T from the iterator
					if instType, ok := returnType.(*types.InstantiatedType); ok {
						if instType.Generic != nil && instType.Generic.Name == "Iterator" && len(instType.TypeArguments) > 0 {
							// Extract T from Iterator<T>
							yieldedType = instType.TypeArguments[0]
						} else {
							// Fallback - try to extract from known types
							switch vt := valueType.(type) {
							case *types.ArrayType:
								yieldedType = vt.ElementType
							case *types.InstantiatedType:
								if vt.Generic != nil && vt.Generic.Name == "Generator" && len(vt.TypeArguments) > 0 {
									yieldedType = vt.TypeArguments[0]
								} else {
									yieldedType = types.Any
								}
							default:
								yieldedType = types.Any
							}
						}
					} else {
						// Fallback - try to extract from known types
						switch vt := valueType.(type) {
						case *types.ArrayType:
							yieldedType = vt.ElementType
						default:
							yieldedType = types.Any
						}
					}
				} else {
					c.reportNotIterable(node.Value, valueType)
					yieldedType = types.Any
				}
			} else {
				c.reportNotIterable(node.Value, valueType)
				yieldedType = types.Any
			}
		} else {
			// Regular yield expression
			yieldedType = valueType
			if declaredYield == nil {
				yieldedType = c.keepYieldedLiteral(valueType, yieldContext)
			}
		}
	}

setYieldedType:
	// An async generator yields what the values given to it are fulfilled with.
	if c.inAsyncFunction && yieldedType != nil {
		yieldedType = c.getAwaitedType(yieldedType)
	}
	// A yielded value must be assignable to the yield type the generator's
	// return annotation declares (a bare yield yields undefined).
	if declaredYield != nil && !node.Delegate && yieldedType != nil && !c.isAssignableWithExpansion(yieldedType, declaredYield) {
		var at parser.Node = node
		if node.Value != nil {
			at = node.Value
		}
		c.addErrorWithCode(at, errors.TS2322, fmt.Sprintf("Type '%s' is not assignable to type '%s'.", yieldedType.String(), declaredYield.String()))
	}
	// 2. For now, set the computed type to the yielded value type
	// In a full implementation, this would be IteratorResult<T, TReturn>
	// but for basic functionality, we'll use the yielded type
	if node.Delegate {
		// yield* evaluates to the delegate's return value.
		resultType := yieldedType
		if node.Value != nil {
			switch name, args := generatorTypeArgs(node.Value.GetComputedType()); name {
			case "Generator", "AsyncGenerator", "Iterator", "AsyncIterator", "Iterable", "AsyncIterable",
				"IterableIterator", "AsyncIterableIterator", "IteratorObject", "AsyncIteratorObject":
				if len(args) >= 2 && args[1] != nil {
					resultType = args[1]
				}
			}
		}
		node.SetComputedType(resultType)
	} else {
		node.SetComputedType(c.yieldResultType())
	}

	// 3. Add validation that yield can only be used in generator functions
	// TODO: Implement generator function context tracking
	// For now, we'll just allow it and let the compiler handle validation

	// 4. Collect yield type for generator type inference (similar to return type collection)
	if c.currentInferredYieldTypes != nil {
		c.currentInferredYieldTypes = append(c.currentInferredYieldTypes, yieldedType)
	}

	// Debug commented out
	// fmt.Fprintf(os.Stderr, "// [Checker YieldExpression] %s type: %s\n",
	//   func() string { if node.Delegate { return "yield* delegation" } else { return "yield" } }(),
	//   yieldedType.String())
}

// checkAwaitExpression checks an await expression and unwraps the Promise type
func (c *Checker) checkAwaitExpression(node *parser.AwaitExpression) {
	c.checkAwaitExpressionIn(node, nil)
}

// checkAwaitExpressionIn checks an await expression whose value is
// contextually typed by expected (or nil). Its operand is then contextually
// typed by expected | PromiseLike<expected>, as tsc's
// getContextualTypeForAwaitOperand does: `const t: [A, B] = await run(async
// () => [a, b])` types the returned literal as the tuple.
func (c *Checker) checkAwaitExpressionIn(node *parser.AwaitExpression, expected types.Type) {
	c.checkTopLevelAwaitFormat(node)
	// 1. Check the argument expression
	if node.Argument != nil {
		if expected != nil && types.PromiseLikeGeneric != nil {
			awaited := c.getAwaitedType(expected)
			operandContext := types.NewUnionType(expected, types.NewInstantiatedType(types.PromiseLikeGeneric, []types.Type{awaited}))
			c.visitWithContext(node.Argument, &ContextualType{ExpectedType: operandContext, IsContextual: true})
		} else {
			c.visit(node.Argument)
		}
		argType := node.Argument.GetComputedType()

		// 2. The awaited type (tsc's getAwaitedType): a Promise<T> or other
		// thenable gives its value, recursively; anything else is itself.
		if argType != nil {
			node.SetComputedType(c.getAwaitedType(argType))
		} else {
			// No type information, default to any
			node.SetComputedType(types.Any)
		}
	} else {
		// No argument (shouldn't happen in valid code)
		node.SetComputedType(types.Undefined)
	}
}

// isSpreadableIterableType returns true if a type has a usable Symbol.iterator
// shape for spread syntax. A bare computed property is not enough because
// classes can define [Symbol.iterator]() without returning an iterator.
// collectionElementType is the element type produced by iterating a built-in
// Set or Map instance: the item for a Set, a [key, value] tuple for a Map.
func collectionElementType(t types.Type) (types.Type, bool) {
	obj, ok := t.(*types.ObjectType)
	if !ok {
		return nil, false
	}
	switch obj.GenericName {
	case "Set", "ReadonlySet":
		if len(obj.GenericArgs) == 1 {
			return obj.GenericArgs[0], true
		}
	case "Map", "ReadonlyMap":
		if len(obj.GenericArgs) == 2 {
			return &types.TupleType{ElementTypes: []types.Type{obj.GenericArgs[0], obj.GenericArgs[1]}}, true
		}
	}
	return nil, false
}

func (c *Checker) isSpreadableIterableType(t types.Type) bool {
	if t == nil {
		return false
	}
	if obj, ok := t.(*types.ObjectType); ok && c.isDefinitelyNotIterable(obj) {
		return false
	}
	if _, ok := collectionElementType(t); ok {
		return true
	}
	if genericType, ok := t.(*types.GenericType); ok {
		if genericType.Name == "Iterable" || genericType.Name == "Iterator" || genericType.Name == "Generator" {
			return true
		}
	}
	if genericRef, ok := t.(*types.GenericTypeAliasForwardReference); ok {
		if genericRef.AliasName == "Iterable" || genericRef.AliasName == "Iterator" || genericRef.AliasName == "Generator" {
			return true
		}
	}
	if parameterizedRef, ok := t.(*types.ParameterizedForwardReferenceType); ok {
		if parameterizedRef.ClassName == "Iterable" || parameterizedRef.ClassName == "Iterator" || parameterizedRef.ClassName == "Generator" {
			return true
		}
	}
	if instantiatedType, ok := t.(*types.InstantiatedType); ok {
		if instantiatedType.Generic != nil && isLibIterationType(instantiatedType.Generic.Name) {
			return true
		}
	}
	methodType := c.getPropertyTypeFromType(t, "__COMPUTED_PROPERTY__", false)
	if methodType == nil || methodType == types.Never {
		return false
	}

	if c.hasIteratorNext(t) {
		return true
	}

	if methodReturn := callableReturnType(methodType); methodReturn != nil && methodReturn != types.Any {
		return c.hasIteratorNext(methodReturn)
	}

	return false
}

func (c *Checker) hasIteratorNext(t types.Type) bool {
	nextType := c.getPropertyTypeFromType(t, "next", false)
	return nextType != nil && nextType != types.Never
}

func (c *Checker) getSpreadElementType(t types.Type) types.Type {
	if t == nil {
		return types.Any
	}
	if elem, ok := collectionElementType(t); ok {
		return elem
	}
	if arrayType, ok := t.(*types.ArrayType); ok {
		if arrayType.ElementType != nil {
			return arrayType.ElementType
		}
		return types.Any
	}
	if tupleType, ok := t.(*types.TupleType); ok {
		return getTupleElementUnion(tupleType)
	}
	if ro, ok := t.(*types.ReadonlyType); ok {
		return c.getSpreadElementType(ro.InnerType)
	}
	if union, ok := t.(*types.UnionType); ok {
		elements := make([]types.Type, len(union.Types))
		for i, member := range union.Types {
			elements[i] = c.getSpreadElementType(member)
		}
		return types.NewUnionType(elements...)
	}
	if instantiatedType, ok := t.(*types.InstantiatedType); ok {
		if instantiatedType.Generic != nil && len(instantiatedType.TypeArguments) > 0 &&
			isLibIterationType(instantiatedType.Generic.Name) {
			return instantiatedType.TypeArguments[0]
		}
	}

	// If t isn't already iterator-shaped (no .next of its own), it's an iterable:
	// resolve its [Symbol.iterator]() return type and look for .next on that instead.
	iteratorType := t
	if !c.hasIteratorNext(t) {
		if methodType := c.getPropertyTypeFromType(t, "__COMPUTED_PROPERTY__", false); methodType != nil && methodType != types.Never {
			if methodReturn := callableReturnType(methodType); methodReturn != nil && methodReturn != types.Any {
				iteratorType = methodReturn
			}
		}
	}

	nextType := c.getPropertyTypeFromType(iteratorType, "next", false)
	nextReturnType := callableReturnType(nextType)
	if nextReturnType == nil || nextReturnType == types.Any || nextReturnType == types.Never {
		return types.Any
	}
	// What an iteration step yields, not what the iterator finally returns.
	if yielded := iterationResultValue(nextReturnType, false); yielded != nil {
		return yielded
	}
	valueType := c.getPropertyTypeFromType(nextReturnType, "value", false)
	if valueType == nil || valueType == types.Never {
		return types.Any
	}
	return valueType
}

func callableReturnType(t types.Type) types.Type {
	objType, ok := t.(*types.ObjectType)
	if !ok || len(objType.CallSigs()) == 0 {
		return nil
	}
	return objType.CallSigs()[0].ReturnType
}

// tupleRestElement is the type of one element of tuple's rest part: its rest
// is recorded as the array type it spreads ([A, ...B[]]).
func tupleRestElement(tuple *types.TupleType) types.Type {
	rest := tuple.RestElementType
	if ro, ok := rest.(*types.ReadonlyType); ok {
		rest = ro.InnerType
	}
	if at, ok := rest.(*types.ArrayType); ok {
		return at.ElementType
	}
	return tuple.RestElementType
}

// getTupleElementUnion creates a union type from all element types in a tuple
// Used when indexing with a general number (not a literal)
func getTupleElementUnion(tuple *types.TupleType) types.Type {
	if len(tuple.ElementTypes) == 0 && tuple.RestElementType == nil {
		return types.Never
	}

	var allTypes []types.Type
	for _, elemType := range tuple.ElementTypes {
		if elemType != nil {
			allTypes = append(allTypes, elemType)
		}
	}

	// Include rest element type if present
	if tuple.RestElementType != nil {
		allTypes = append(allTypes, tupleRestElement(tuple))
	}

	if len(allTypes) == 0 {
		return types.Never
	}
	if len(allTypes) == 1 {
		return allTypes[0]
	}
	return types.NewUnionType(allTypes...)
}

// classHasExtendsClause reports whether the named class (or something we cannot
// look up) may inherit members, so missing statics should not be diagnosed.
func (c *Checker) classHasExtendsClause(className string) bool {
	instance := c.getClassInstanceType(className)
	return instance == nil || instance.ClassMeta == nil || instance.ClassMeta.HasExtendsClause
}

// nullishConstraintsExposed replaces the type parameters among t's members
// whose constraint admits null or undefined by that constraint, so that both
// can be removed (tsc's NonNullable<T> reads the members T's constraint has).
func nullishConstraintsExposed(t types.Type) types.Type {
	changed := false
	members := append([]types.Type(nil), unionMembers(t)...)
	for i, m := range members {
		if tp, ok := m.(*types.TypeParameterType); ok && tp.Parameter != nil && tp.Parameter.Constraint != nil {
			if hasNull, hasUndefined, _ := nullishFacts(tp.Parameter.Constraint); hasNull || hasUndefined {
				members[i], changed = tp.Parameter.Constraint, true
			}
		}
	}
	if !changed {
		return t
	}
	return types.NewUnionType(members...)
}

// checkOptionalLink types one `?.` link: build makes the plain access or
// call on a stand-in for the non-nullish head. short reports whether the head
// can be nullish, which ends the chain and makes the whole of it undefined.
func (c *Checker) checkOptionalLink(head types.Type, build func(*parser.ChainBase) parser.Expression) (result types.Type, short bool) {
	if head == nil {
		head = types.Any
	}
	head = nullishConstraintsExposed(c.exposedElement(head))
	nonNullish := types.RemoveNullishTypes(head)
	onlyNullish := nonNullish == nil || nonNullish == types.Never
	base := &parser.ChainBase{}
	if onlyNullish {
		// Nothing is accessed, but the operands are still checked.
		base.SetComputedType(types.Any)
	} else {
		base.SetComputedType(nonNullish)
	}
	link := build(base)
	base.Token = parser.GetTokenFromNode(link)
	c.visit(link)
	if onlyNullish {
		return types.Undefined, true
	}
	if result = link.GetComputedType(); result == nil {
		result = types.Any
	}
	hasNull, hasUndefined, _ := nullishFacts(head)
	return result, hasNull || hasUndefined
}

// checkOptionalContinuation types the rest of an optional chain (`.c`, `[i]`,
// `(args)` after `a?.b`) against its head's type and returns the type of the
// whole chain, which gains undefined when the head may be skipped (short). The continuation's root receiver is nil in the
// tree; a ChainBase carrying the head type stands in for it while it is typed.
// receiver is the head's own object (a call's `this`), operand the head itself.
func (c *Checker) checkOptionalContinuation(cont parser.Expression, head types.Type, short bool, receiver, operand parser.Expression) types.Type {
	whole := func(t types.Type) types.Type {
		if t == nil || t == types.Any {
			return types.Any
		}
		if short {
			return types.NewUnionType(t, types.Undefined)
		}
		return t
	}
	if cont == nil || head == types.Undefined && short {
		return whole(head)
	}

	base := &parser.ChainBase{Token: parser.GetTokenFromNode(cont), Receiver: receiver, Operand: operand}
	base.SetComputedType(head)

	var restore func()
	// Find the innermost link, whose receiver slot is nil.
	cur := cont
	for {
		switch n := cur.(type) {
		case *parser.MemberExpression:
			if n.Object == nil {
				n.Object = base
				restore = func() { n.Object = nil }
			} else {
				cur = n.Object
				continue
			}
		case *parser.IndexExpression:
			if n.Left == nil {
				n.Left = base
				restore = func() { n.Left = nil }
			} else {
				cur = n.Left
				continue
			}
		case *parser.CallExpression:
			if n.Function == nil {
				n.Function = base
				restore = func() { n.Function = nil }
			} else {
				cur = n.Function
				continue
			}
		case *parser.NonNullExpression:
			if n.Expression == nil {
				n.Expression = base
				restore = func() { n.Expression = nil }
			} else {
				cur = n.Expression
				continue
			}
		default:
			return whole(head)
		}
		break
	}
	defer restore()
	if c.chainLinkReceivers == nil {
		c.chainLinkReceivers = map[parser.Expression]types.Type{}
	}
	c.chainLinkReceivers[cur] = types.RemoveNullishTypes(head)

	c.visit(cont)
	return whole(cont.GetComputedType())
}

// builtinGenericCtorResult types `new Map<K, V>()` and its siblings. Built-in
// collection constructors are declared as callable (not constructable) types
// whose return type is the generic instance type, so the construct result is
// that type instantiated with the written type arguments; type parameters
// without an argument are any. It returns nil for any other constructor.
func (c *Checker) builtinGenericCtorResult(ctor types.Type, typeArgs []types.Type, callArgs []parser.Expression) types.Type {
	obj, ok := ctor.(*types.ObjectType)
	if g, isGeneric := ctor.(*types.GenericType); isGeneric {
		obj, ok = g.Body.(*types.ObjectType)
	}
	if ok && obj != nil && len(obj.ConstructSigs()) == 0 && len(obj.CallSigs()) > 0 && len(typeArgs) == 1 {
		// new Array<T>() is T[].
		if arr, isArr := obj.CallSigs()[0].ReturnType.(*types.ArrayType); isArr && arr.ElementType == types.Any {
			return &types.ArrayType{ElementType: typeArgs[0]}
		}
	}
	instance := builtinInstanceOf(ctor)
	if instance == nil {
		return nil
	}
	args := make([]types.Type, len(instance.TypeParameters))
	var inferred []types.Type
	if len(typeArgs) == 0 && (instance.Name == "Map" || instance.Name == "Set") {
		inferred = c.inferCollectionTypeArgs(len(args), callArgs)
	}
	for i := range args {
		switch {
		case i < len(typeArgs):
			args[i] = typeArgs[i]
		case i < len(inferred) && inferred[i] != nil:
			args[i] = inferred[i]
		default:
			args[i] = types.Any
		}
	}
	return c.instantiateGenericType(instance, args, nil)
}

// stringIndexValueType is the value type of obj's string (or any) index
// signature, or nil when it has none.
func stringIndexValueType(obj *types.ObjectType) types.Type {
	for _, sig := range obj.IndexSigs() {
		if sig.KeyType == types.String || sig.KeyType == types.Any {
			if sig.ValueType == nil {
				return types.Any
			}
			return sig.ValueType
		}
	}
	return nil
}

// inferCollectionTypeArgs infers the type arguments of `new Map(entries)` and
// `new Set(items)` from the iterable written as the argument: the union of the
// (widened) key and value types of the entries, or of the items. It returns nil
// when the argument says nothing (`new Map()`, a non-literal iterable).
func (c *Checker) inferCollectionTypeArgs(paramCount int, callArgs []parser.Expression) []types.Type {
	if len(callArgs) == 0 {
		return nil
	}
	widen := func(e parser.Expression) types.Type {
		t := e.GetComputedType()
		if t == nil {
			return nil
		}
		return c.widenKept(t)
	}
	union := func(ts []types.Type) types.Type {
		if len(ts) == 0 {
			return nil
		}
		return types.NewUnionType(ts...)
	}
	lit, isLit := callArgs[0].(*parser.ArrayLiteral)
	switch paramCount {
	case 1:
		if isLit {
			var items []types.Type
			for _, el := range lit.Elements {
				if _, spread := el.(*parser.SpreadElement); spread {
					return nil
				}
				if t := widen(el); t != nil {
					items = append(items, t)
				}
			}
			return []types.Type{union(items)}
		}
		if arr, ok := callArgs[0].GetComputedType().(*types.ArrayType); ok {
			return []types.Type{arr.ElementType}
		}
	case 2:
		if !isLit {
			return nil
		}
		var keys, values []types.Type
		for _, el := range lit.Elements {
			pair, ok := el.(*parser.ArrayLiteral)
			if !ok || len(pair.Elements) != 2 {
				return nil
			}
			if k := widen(pair.Elements[0]); k != nil {
				keys = append(keys, k)
			}
			if v := widen(pair.Elements[1]); v != nil {
				values = append(values, v)
			}
		}
		return []types.Type{union(keys), union(values)}
	}
	return nil
}

// maxAliasInstantiationDepth bounds nested instantiateAliasReference calls.
const maxAliasInstantiationDepth = 50

// wantsTemplateLiteralType reports whether a contextual type makes a template
// expression a template literal type, as tsc's isTemplateLiteralContextualType:
// it is (or has a member that is) a string literal or template literal type.
func wantsTemplateLiteralType(t types.Type) bool {
	switch tt := t.(type) {
	case *types.TemplateLiteralType:
		return true
	case *types.LiteralType:
		return tt.Value.Type() == vm.TypeString
	case *types.UnionType:
		for _, m := range tt.Types {
			if wantsTemplateLiteralType(m) {
				return true
			}
		}
	case *types.TypeParameterType:
		// `T extends string` takes the template literal type.
		return tt.Parameter != nil && tt.Parameter.Constraint != nil && hasStringConstraint(tt.Parameter.Constraint, 0)
	}
	return false
}

// hasStringConstraint reports whether constraint admits strings by name:
// string, a string-like type, or a union, intersection or conditional type
// with one.
func hasStringConstraint(constraint types.Type, depth int) bool {
	some := func(ts ...types.Type) bool {
		return slices.ContainsFunc(ts, func(t types.Type) bool { return depth < 8 && t != nil && hasStringConstraint(t, depth+1) })
	}
	switch t := constraint.(type) {
	case *types.LiteralType:
		return t.Value.Type() == vm.TypeString
	case *types.TemplateLiteralType, *types.StringMappingType, *types.KeyofType:
		return true
	case *types.UnionType:
		return some(t.Types...)
	case *types.IntersectionType:
		return some(t.Types...)
	case *types.ConditionalType:
		return some(t.TrueType, t.FalseType)
	case *types.TypeParameterType:
		return t.Parameter != nil && some(t.Parameter.Constraint)
	}
	return constraint == types.String
}

// templateExpressionType is the template literal type of a template
// expression: its text with the types of its substitutions.
func (c *Checker) templateExpressionType(node *parser.TemplateLiteral) types.Type {
	var parts []types.TemplateLiteralPart
	for _, part := range node.Parts {
		if sp, ok := part.(*parser.TemplateStringPart); ok {
			if sp.Value != "" {
				parts = append(parts, types.TemplateLiteralPart{IsLiteral: true, Literal: sp.Value})
			}
			continue
		}
		e, ok := part.(parser.Expression)
		if !ok {
			return types.String
		}
		t := e.GetComputedType()
		if t == nil {
			return types.String
		}
		parts = append(parts, types.TemplateLiteralPart{Type: t})
	}
	tlt := &types.TemplateLiteralType{Parts: parts}
	if computed := c.computeTemplateLiteralType(tlt); computed != nil {
		return computed
	}
	return tlt
}

// reportConstructArity reports TS2554 when a new expression passes a number
// of arguments a non-variadic construct signature does not take.
func (c *Checker) reportConstructArity(node *parser.NewExpression, sig *types.Signature) {
	if c.reportSpreadArity(node.Arguments, sig) || sig.IsVariadic || sig.RestParameterType != nil {
		return
	}
	actual := c.calculateEffectiveArgCount(node.Arguments)
	if actual < 0 {
		return
	}
	max := len(sig.ParameterTypes)
	min := requiredParameterCount(sig)
	if actual < min || actual > max {
		c.reportArity(node, node.Arguments, min, max, actual)
	}
}

// checkNewOnCallSignature reports `new` applied to a type with call but no
// construct signatures: under noImplicitAny the result is an implicit any
// (TS7009); otherwise only a void function may be called that way (TS2350).
// An any return is often an inference fallback and is not judged. Built-in
// constructors are modelled as callable types with a prototype, so
// only types without one are judged.
func (c *Checker) checkNewOnCallSignature(node *parser.NewExpression, obj *types.ObjectType) {
	sigs := obj.CallSigs()
	if len(sigs) == 0 {
		return
	}
	if c.jsSource && !sigs[0].IsMethodDecl {
		// FIXME: in a JavaScript file any function that is not an arrow
		// function, method or generator may be a constructor (tsc's
		// isJSConstructor); a signature records only object literal
		// methods, so an arrow function is not judged either.
		return
	}
	if _, hasProto := obj.EffectiveProperty("prototype"); hasProto {
		return
	}
	if c.noImplicitAny {
		c.addErrorWithCode(node, errors.TS7009, "'new' expression, whose target lacks a construct signature, implicitly has an 'any' type.")
		return
	}
	if rt := sigs[0].ReturnType; rt != nil && rt != types.Void && rt != types.Undefined && rt != types.Any {
		c.addErrorWithCode(node, errors.TS2350, "Only a void function can be called with the 'new' keyword.")
	}
}

// unionAccessConflict reports whether a union has no property name because
// the property is private or protected in one constituent and declared
// elsewhere (another class, or a plain object type) in another
// (tsc's createUnionOrIntersectionProperty).
func unionAccessConflict(members []types.Type, name string) bool {
	nonPublic := false
	decls := map[string]bool{}
	for _, m := range members {
		obj, ok := m.(*types.ObjectType)
		if !ok {
			decls[fmt.Sprintf("%p", m)] = true
			continue
		}
		if obj.ClassMeta == nil || !obj.ClassMeta.IsClassInstance {
			decls[fmt.Sprintf("%p", obj)] = true
			continue
		}
		decls["class "+obj.ClassMeta.ClassName] = true
		if info := obj.ClassMeta.GetMemberAccess(name); info != nil && info.AccessLevel != types.AccessPublic {
			nonPublic = true
		}
	}
	return nonPublic && len(decls) > 1
}

// checkConstructorVisibility reports `new C()` outside the class when C's
// constructor is private (TS2673), or outside C and its subclasses when it
// is protected (TS2674), and whether it is accessible.
func (c *Checker) checkConstructorVisibility(node *parser.NewExpression, ctor types.Type) bool {
	if g, ok := ctor.(*types.GenericType); ok {
		ctor = g.Body
	}
	obj, ok := ctor.(*types.ObjectType)
	if !ok || obj.ClassMeta == nil || !obj.ClassMeta.IsClassConstructor || obj.ClassMeta.ConstructorAccess == types.AccessPublic {
		return true
	}
	name := obj.ClassMeta.DisplayName()
	var instance *types.ObjectType
	if sigs := obj.ConstructSigs(); len(sigs) > 0 {
		instance, _ = sigs[0].ReturnType.(*types.ObjectType)
	}
	if c.insideClassDecl(obj.ClassMeta, node) {
		return true
	}
	if current := c.currentClassInstanceType; current != nil && current.ClassMeta != nil {
		if obj.ClassMeta.ConstructorAccess == types.AccessProtected && instance != nil && classChainContains(current, instance, 0) {
			return true
		}
	}
	if obj.ClassMeta.ConstructorAccess == types.AccessPrivate {
		c.addErrorWithCode(node, "TS2673", fmt.Sprintf("Constructor of class '%s' is private and only accessible within the class declaration.", name))
	} else {
		c.addErrorWithCode(node, "TS2674", fmt.Sprintf("Constructor of class '%s' is protected and only accessible within the class declaration.", name))
	}
	return false
}

// hasTopLevelSpread reports whether an array literal spreads anything into
// itself.
func hasTopLevelSpread(lit *parser.ArrayLiteral) bool {
	for _, e := range lit.Elements {
		if _, isSpread := e.(*parser.SpreadElement); isSpread {
			return true
		}
	}
	return false
}

// checkTupleLiteralWithSpreads types an array literal with spreads against a
// tuple, as tsc does: a spread of a fixed-length tuple fills the positions it
// covers (`[null, ...reg]` against `[null | number, Kind, number]`), any other
// spread and what follows it go into the rest (`[[obj], ...chunks]`). Each
// element takes the contextual type of its position, and the literal is a
// tuple of what it holds.
func (c *Checker) checkTupleLiteralWithSpreads(node *parser.ArrayLiteral, tuple *types.TupleType) {
	fixed := len(tuple.ElementTypes)
	var restElem types.Type
	if arr, ok := tuple.RestElementType.(*types.ArrayType); ok {
		restElem = arr.ElementType
	}
	contextAt := func(pos int) types.Type {
		if pos < fixed {
			return tuple.ElementTypes[pos]
		}
		return restElem
	}
	var elemTypes, restTypes []types.Type
	inRest := false
	add := func(t types.Type) {
		if inRest {
			restTypes = append(restTypes, t)
		} else {
			elemTypes = append(elemTypes, t)
		}
	}
	for _, e := range node.Elements {
		spread, isSpread := e.(*parser.SpreadElement)
		if !isSpread {
			if expected := contextAt(len(elemTypes)); expected != nil && !inRest {
				c.visitWithContext(e, &ContextualType{ExpectedType: expected, IsContextual: true})
			} else if inRest && restElem != nil {
				c.visitWithContext(e, &ContextualType{ExpectedType: restElem, IsContextual: true})
			} else {
				c.visit(e)
			}
			t := e.GetComputedType()
			if t == nil {
				t = types.Any
			}
			add(t)
			continue
		}
		c.visit(spread.Argument)
		spreadType := spread.Argument.GetComputedType()
		if spreadType == nil {
			spreadType = types.Any
		}
		spread.SetComputedType(spreadType)
		t := stripReadonlyArrays(spreadType)
		if st, isTuple := t.(*types.TupleType); isTuple && st.RestElementType == nil && !slices.Contains(st.OptionalElements, true) {
			for _, et := range st.ElementTypes {
				add(et)
			}
			continue
		}
		if arr, isArray := t.(*types.ArrayType); isArray {
			t = arr.ElementType
		} else if t != types.Any && c.isSpreadableIterableType(t) {
			t = c.getSpreadElementType(t)
		} else if t != types.Any {
			c.reportNotIterable(spread.Argument, t)
			t = types.Any
		}
		inRest = true
		restTypes = append(restTypes, t)
	}
	result := &types.TupleType{ElementTypes: elemTypes}
	if len(restTypes) > 0 {
		result.RestElementType = &types.ArrayType{ElementType: types.NewUnionType(restTypes...)}
	}
	node.SetComputedType(result)
}

// literalKeptByContext is tsc's isLiteralOfContextualType: a literal keeps
// its literal type where the contextual type has literals of its kind
// (`[1]` against `[1 | 2]` is [1], against `[unknown]` is [number]).
func literalKeptByContext(lit *types.LiteralType, ctx types.Type) bool {
	switch ct := ctx.(type) {
	case nil:
		return false
	case *types.UnionType:
		for _, m := range ct.Types {
			if literalKeptByContext(lit, m) {
				return true
			}
		}
		return false
	case *types.LiteralType:
		return lit.Value.Type() == ct.Value.Type() ||
			isNumberValue(lit.Value) && isNumberValue(ct.Value)
	case *types.TemplateLiteralType, *types.StringMappingType:
		return lit.Value.Type() == vm.TypeString
	}
	return ctx == types.Boolean && lit.Value.Type() == vm.TypeBoolean
}

func isNumberValue(v vm.Value) bool {
	return v.Type() == vm.TypeFloatNumber || v.Type() == vm.TypeIntegerNumber
}

// mentionsTypeofType reports whether t is, or is a union or intersection
// with, a `typeof x` not yet settled to x's type.
func mentionsTypeofType(t types.Type) bool {
	switch tt := t.(type) {
	case *types.TypeofType:
		return true
	case *types.UnionType:
		for _, m := range tt.Types {
			if mentionsTypeofType(m) {
				return true
			}
		}
	case *types.IntersectionType:
		for _, m := range tt.Types {
			if mentionsTypeofType(m) {
				return true
			}
		}
	}
	return false
}

// awaitedReference evaluates the lib's Awaited<T> once its argument names no
// type parameter, with getAwaitedType's semantics (a thenable gives its
// fulfilment value, recursively, member by member over a union). A deferred
// Awaited<T> stays a reference. nil for any other name.
func (c *Checker) awaitedReference(ref *types.GenericTypeAliasForwardReference) types.Type {
	if ref.AliasName != "Awaited" || len(ref.TypeArguments) != 1 || ref.TypeArguments[0] == nil {
		return nil
	}
	arg := c.settleType(ref.TypeArguments[0])
	if c.typeContainsTypeParameter(arg) || c.reachesUnresolvedTypeof(arg, 0) || awaitedArgPending(arg) {
		return nil
	}
	// (Its conditional type infers the value as unknown where there is none.)
	return c.awaitedTypeOr(arg, types.Unknown)
}

// awaitedArgPending reports whether t still has a member that is not yet a
// type (a reference or conditional waiting on its arguments): awaiting it now
// would keep it as it is.
func awaitedArgPending(t types.Type) bool {
	switch tt := t.(type) {
	case *types.UnionType:
		for _, m := range tt.Types {
			if awaitedArgPending(m) {
				return true
			}
		}
	case *types.GenericTypeAliasForwardReference, *types.TypeAliasForwardReference, *types.ConditionalType,
		*types.IndexedAccessType, *types.InferType, *types.TypeofType, *types.KeyofType:
		return true
	}
	return false
}

// asyncIterationYieldType is the type an async iterable t yields: the
// `value` of the not-done results its [Symbol.asyncIterator]().next()
// resolves to. false when t has no [Symbol.asyncIterator].
func (c *Checker) asyncIterationYieldType(t types.Type) (types.Type, bool) {
	method := c.getPropertyTypeFromType(t, "@@symbol:asyncIterator", false)
	if method == nil || method == types.Never {
		return nil, false
	}
	iterator := callableReturnType(method)
	if iterator == nil || iterator == types.Any {
		return types.Any, true
	}
	next := callableReturnType(c.getPropertyTypeFromType(iterator, "next", false))
	if next == nil {
		return types.Any, true
	}
	if y := iterationResultValue(c.getAwaitedType(next), false); y != nil {
		return y, true
	}
	return types.Any, true
}

// mixedIterationYieldType is what `yield*` of an async generator yields from t,
// a union with async iterables and iterables. false when t is no such union.
func (c *Checker) mixedIterationYieldType(t types.Type) (types.Type, bool) {
	union, ok := t.(*types.UnionType)
	if !ok {
		return nil, false
	}
	yields := make([]types.Type, len(union.Types))
	async := false
	for i, m := range union.Types {
		if y, ok := c.asyncIterationYieldType(m); ok {
			yields[i], async = y, true
		} else if c.isDefinitelyNotIterable(m) {
			return nil, false
		} else {
			yields[i] = c.getSpreadElementType(m)
		}
	}
	return types.NewUnionType(yields...), async
}

// isLibIterationType reports whether name is a lib generic whose first type
// argument is what iterating a value of it yields.
func isLibIterationType(name string) bool {
	switch name {
	case "Iterable", "Iterator", "Generator", "IterableIterator", "IteratorObject",
		"ArrayIterator", "MapIterator", "SetIterator", "StringIterator":
		return true
	}
	return false
}

// objectLiteralKeyOrder is the order an object literal's properties were
// first written in (a spread contributes its operand's properties where it
// stands), which its type lists them in, as tsc's symbol table does.
func objectLiteralKeyOrder(node *parser.ObjectLiteral) []string {
	var order []string
	for _, prop := range node.Properties {
		if prop == nil {
			continue
		}
		switch key := prop.Key.(type) {
		case *parser.Identifier:
			order = append(order, key.Value)
		case *parser.StringLiteral:
			order = append(order, key.Value)
		case *parser.NumberLiteral:
			order = append(order, jsNumberKey(key.Value))
		case *parser.BigIntLiteral:
			order = append(order, key.Value)
		case *parser.SpreadElement:
			if obj, ok := key.Argument.GetComputedType().(*types.ObjectType); ok {
				order = append(order, obj.PropertyNames()...)
			}
		}
	}
	return order
}

// markObjectLiteral notes that t is the type of an object literal, unless a
// spread gave it members the literal does not name.
func markObjectLiteral(t *types.ObjectType, node *parser.ObjectLiteral) {
	for _, p := range node.Properties {
		if _, spread := p.Key.(*parser.SpreadElement); spread {
			t.SpreadLiteral = true
			return
		}
	}
	t.ObjectLiteral = true
	t.FreshLiteral = true
}

// checkMemberExpressionOn checks node as an access on a value of type t, what
// the type of its object stands for. The object is not visited again: that
// would give it back the type t was made from.
func (c *Checker) checkMemberExpressionOn(node *parser.MemberExpression, t types.Type) {
	base := &parser.ChainBase{Token: parser.GetTokenFromNode(node.Object), Receiver: node.Object, Operand: node.Object}
	base.SetComputedType(t)
	access := &parser.MemberExpression{Token: node.Token, Object: base, Property: node.Property}
	c.checkMemberExpression(access)
	node.SetComputedType(access.GetComputedType())
}
