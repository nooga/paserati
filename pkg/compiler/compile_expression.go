package compiler

import (
	"fmt"
	"math/big"
	"slices"
	"strings"

	"github.com/nooga/paserati/pkg/errors"
	"github.com/nooga/paserati/pkg/parser"
	"github.com/nooga/paserati/pkg/types"
	"github.com/nooga/paserati/pkg/vm"
)

// Helper functions for detecting null and undefined literals
func isNullLiteral(node parser.Expression) bool {
	_, ok := node.(*parser.NullLiteral)
	return ok
}

func isUndefinedLiteral(node parser.Expression) bool {
	_, ok := node.(*parser.UndefinedLiteral)
	return ok
}

// isUnshadowedUndefinedLiteral reports whether node is the literal `undefined`
// AND no local binding named 'undefined' shadows it in the current scope.
// 'undefined' is an ordinary identifier, not a reserved word, so it can be
// shadowed (#440); the null/undefined comparison peepholes below must not
// fire when it has been.
func (c *Compiler) isUnshadowedUndefinedLiteral(node parser.Expression) bool {
	if !isUndefinedLiteral(node) {
		return false
	}
	_, _, foundLocal := c.currentSymbolTable.Resolve("undefined")
	foundImport := c.moduleBindings != nil && c.moduleBindings.IsImported("undefined")
	return !foundLocal && !foundImport
}

// isDataProperty checks if a type represents a data property (as opposed to a getter/setter)
func (c *Compiler) isDataProperty(propType types.Type) bool {
	// Check for primitive types
	if propType == types.String || propType == types.Number || propType == types.Boolean {
		return true
	}

	switch propType.(type) {
	case *types.Primitive:
		return true // All primitive types are data properties
	case *types.LiteralType:
		return true // Literal types are data properties
	case *types.UnionType, *types.IntersectionType:
		return true // These are typically data types
	case *types.ArrayType:
		return true
	case *types.ObjectType:
		// For object types, check if it's a function type (getters return function types)
		objType := propType.(*types.ObjectType)
		// If it has call signatures, it's probably a getter method, not a data property
		return len(objType.CallSigs()) == 0
	default:
		return true // Default to treating as data property
	}
}

// emitOptimisticGetterCall emits bytecode that tries to call a getter, but falls back to regular property access
func (c *Compiler) emitOptimisticGetterCall(hint Register, methodReg Register, objectReg Register, propertyName string, line int) {
	// Check if the method (getter) is undefined
	undefinedReg := c.regAlloc.Alloc()
	defer c.regAlloc.Free(undefinedReg)
	c.emitLoadUndefined(undefinedReg, line)

	// Compare getter method with undefined
	compareReg := c.regAlloc.Alloc()
	defer c.regAlloc.Free(compareReg)
	c.emitStrictEqual(compareReg, methodReg, undefinedReg, line)

	// Jump to fallback if getter is undefined (comparison is true)
	jumpToFallbackPos := c.emitPlaceholderJump(vm.OpJumpIfFalse, compareReg, line)

	// Fallback: regular property access (getter is undefined)
	propertyIdx := c.chunk.AddConstant(vm.String(propertyName))
	c.emitGetProp(hint, objectReg, propertyIdx, line)

	// Jump over getter call
	jumpOverGetterPos := c.emitPlaceholderJump(vm.OpJump, 0, line)

	// Getter exists - call it
	c.patchJump(jumpToFallbackPos)
	c.emitCallMethod(hint, methodReg, objectReg, 0, line)

	// Patch the jump over getter call
	c.patchJump(jumpOverGetterPos)
}

// emitOptimisticSetterCall emits bytecode that tries to call a setter, but falls back to regular property assignment
func (c *Compiler) emitOptimisticSetterCall(methodReg Register, objectReg Register, valueReg Register, propertyConstIdx uint16, line int) {
	// Check if the method (setter) is undefined
	undefinedReg := c.regAlloc.Alloc()
	defer c.regAlloc.Free(undefinedReg)
	c.emitLoadUndefined(undefinedReg, line)

	// Compare setter method with undefined
	compareReg := c.regAlloc.Alloc()
	defer c.regAlloc.Free(compareReg)
	c.emitStrictEqual(compareReg, methodReg, undefinedReg, line)

	// Jump to fallback if setter is undefined (comparison is true)
	jumpToFallbackPos := c.emitPlaceholderJump(vm.OpJumpIfFalse, compareReg, line)

	// Fallback: regular property assignment (setter is undefined)
	c.emitSetProp(objectReg, valueReg, propertyConstIdx, line)

	// Jump over setter call
	jumpOverSetterPos := c.emitPlaceholderJump(vm.OpJump, 0, line)

	// Setter exists - call it
	c.patchJump(jumpToFallbackPos)
	dummyResultReg := c.regAlloc.Alloc()
	defer c.regAlloc.Free(dummyResultReg)
	c.emitCallMethod(dummyResultReg, methodReg, objectReg, 1, line)

	// Patch the jump over setter call
	c.patchJump(jumpOverSetterPos)
}

func (c *Compiler) compileNewExpression(node *parser.NewExpression, hint Register) (Register, errors.PaseratiError) {
	// Manage temporary registers with automatic cleanup
	var tempRegs []Register
	defer func() {
		for _, reg := range tempRegs {
			c.regAlloc.Free(reg)
		}
	}()

	// Check if any argument uses spread syntax
	hasSpread := c.hasSpreadArgument(node.Arguments)
	if hasSpread {
		// Use spread call mechanism for new Foo(...args)
		return c.compileSpreadNewExpression(node, hint, &tempRegs)
	}

	// 1. Determine total argument count needed
	totalArgCount := c.determineTotalArgCountForNew(node)

	// 2. For OpNew, we need constructor + arguments in contiguous registers
	// Allocate a contiguous block: [constructor, arg1, arg2, ...]
	totalRegs := 1 + totalArgCount // constructor + arguments

	// Check for register exhaustion before attempting allocation. Compare
	// against registerLimit (255), not a raw 256 - see the comment on
	// registerLimit in regalloc.go for why 255 is the real boundary (256 is
	// exclusive of register 255, the NoHint sentinel).
	if int(c.regAlloc.nextReg)+totalRegs > registerLimit {
		return BadRegister, NewCompileError(node, fmt.Sprintf(
			"register exhaustion: too many arguments for a single `new` call (needs %d contiguous registers, only %d available)",
			totalRegs, registerLimit-int(c.regAlloc.nextReg)))
	}

	constructorReg := c.regAlloc.AllocContiguous(totalRegs)
	// Add all registers to tempRegs for cleanup
	for i := 0; i < totalRegs; i++ {
		tempRegs = append(tempRegs, constructorReg+Register(i))
	}

	// 3. Compile constructor into first register
	_, err := c.compileNode(node.Constructor, constructorReg)
	if err != nil {
		return BadRegister, err
	}

	// 4. Compile arguments with optional parameter handling (same as CallExpression)
	_, actualArgCount, err := c.compileArgumentsWithOptionalHandlingForNew(node, constructorReg+1)
	if err != nil {
		return BadRegister, err
	}

	// 5. Emit OpNew (constructor call) using hint as result register
	// Regular new Constructor() calls don't inherit new.target from caller
	c.emitNew(hint, constructorReg, byte(actualArgCount), false, node.Token.Line)

	return hint, nil
}

// compileMemberExpression compiles expressions like obj.prop or obj['prop'] (latter is future work)
func (c *Compiler) compileMemberExpression(node *parser.MemberExpression, hint Register) (Register, errors.PaseratiError) {
	// Manage temporary registers with automatic cleanup
	var tempRegs []Register
	defer func() {
		for _, reg := range tempRegs {
			c.regAlloc.Free(reg)
		}
	}()

	// 1. Check for super member access (super.method)
	if _, isSuperMember := node.Object.(*parser.SuperExpression); isSuperMember {
		if err := c.checkSuperPropertyAllowed(node.Object); err != nil {
			return BadRegister, err
		}
		return c.compileSuperMemberExpression(node, hint, &tempRegs)
	}

	// 1. Compile the object part
	objectReg := c.regAlloc.Alloc()
	tempRegs = append(tempRegs, objectReg)
	_, err := c.compileNode(node.Object, objectReg)
	if err != nil {
		return BadRegister, NewCompileError(node.Object, "error compiling object part of member expression").CausedBy(err)
	}

	// 2. Check if this is a computed property access
	var isComputedProperty bool
	var propertyName string
	var propertyReg Register

	if computedKey, ok := node.Property.(*parser.ComputedPropertyName); ok {
		// This is a computed property: obj[expr]
		isComputedProperty = true
		propertyReg = c.regAlloc.Alloc()
		tempRegs = append(tempRegs, propertyReg)
		_, err := c.compileNode(computedKey.Expr, propertyReg)
		if err != nil {
			return BadRegister, NewCompileError(computedKey.Expr, "error compiling computed property key").CausedBy(err)
		}
		propertyName = "__computed__" // For debug purposes only
		// Note: if the computed key evaluates to a well-known symbol (e.g., Symbol.iterator),
		// the VM OpGetIndex will handle symbol identity efficiently. No extra emission needed here.
	} else {
		// Regular property access: obj.prop
		isComputedProperty = false
		propertyName = c.extractPropertyName(node.Property)
	}

	// 2.5. Check for private field access (ECMAScript # fields)
	if !isComputedProperty && len(propertyName) > 0 && propertyName[0] == '#' {
		// Private field access: obj.#field
		// Strip the # prefix for storage (internal representation)
		fieldName := propertyName[1:]
		// Use branded key to distinguish private fields with same name in different classes
		brandedKey := c.getPrivateFieldKey(fieldName)
		nameConstIdx := c.chunk.AddConstant(vm.String(brandedKey))
		c.emitGetPrivateField(hint, objectReg, nameConstIdx, node.Token.Line)
		return hint, nil
	}

	// 3. Handle Symbol.iterator special case
	objectStaticType := node.Object.GetComputedType()
	if objectStaticType == nil {
		// REGRESSION FIX: Handle Symbol.iterator when type checking didn't set computed type
		// This is a workaround for the with statement regression
		if identNode, ok := node.Object.(*parser.Identifier); ok && identNode.Value == "Symbol" {
			// Skip optimization and use direct property access
			propertyIdx := c.chunk.AddConstant(vm.String(propertyName))
			c.emitGetProp(hint, objectReg, propertyIdx, node.Token.Line)
			return hint, nil
		}
	}

	// 4. Special case for .length (moved before optimistic getter to fix try/finally blocks)
	if !isComputedProperty && propertyName == "length" {
		// Check the static type provided by the checker
		objectStaticType := node.Object.GetComputedType()
		if objectStaticType == nil {
			// This can happen in finally blocks where type information may not be fully tracked
			// Use OpGetProp with the actual property name "length" instead of optimistic getter
			// debug disabled
		} else {
			// Widen the type to handle cases like `string | null` having `.length`
			widenedObjectType := c.widenedType(objectStaticType)

			// Check if the widened type supports .length
			_, isArray := widenedObjectType.(*types.ArrayType)
			if isArray || widenedObjectType == types.String {
				// Emit specialized OpGetLength using hint as destination
				c.emitGetLength(hint, objectReg, node.Token.Line)
				return hint, nil // Handled by OpGetLength
			}
			// If type doesn't support .length, fall through to generic OpGetProp
			// The type checker *should* have caught this, but OpGetProp will likely return undefined/error at runtime.
			// debug disabled
		}

		// For .length property access without type info, always use OpGetProp with "length"
		// This ensures string.length works even in try/finally blocks where objectStaticType is nil
		propertyIdx := c.chunk.AddConstant(vm.String(propertyName))
		c.emitGetProp(hint, objectReg, propertyIdx, node.Token.Line)
		return hint, nil
	}

	// 5. Emit appropriate property access instruction
	if isComputedProperty {
		// Use OpGetIndex for computed properties: hint = objectReg[propertyReg]
		c.emitOpCode(vm.OpGetIndex, node.Token.Line)
		c.emitByte(byte(hint))        // Destination register
		c.emitByte(byte(objectReg))   // Object register
		c.emitByte(byte(propertyReg)) // Key register (computed at runtime)
	} else {
		// Use OpGetProp for static properties: hint = objectReg.propertyName
		nameConstIdx := c.chunk.AddConstant(vm.String(propertyName))
		c.emitGetProp(hint, objectReg, nameConstIdx, node.Token.Line) // Use '.' token line
	}

	return hint, nil
}

// compileOptionalChainingExpression compiles optional chaining property access (e.g., obj?.prop)
// This is similar to compileMemberExpression but adds null/undefined checks.
// It also handles continuation chains (e.g., obj?.a.b.c) by short-circuiting the entire chain.
func (c *Compiler) compileOptionalChainingExpression(node *parser.OptionalChainingExpression, hint Register) (Register, errors.PaseratiError) {
	// Manage temporary registers with automatic cleanup
	var tempRegs []Register
	defer func() {
		for _, reg := range tempRegs {
			c.regAlloc.Free(reg)
		}
	}()

	// 1. Compile the object part
	objectReg := c.regAlloc.Alloc()
	tempRegs = append(tempRegs, objectReg)
	_, err := c.compileNode(node.Object, objectReg)
	if err != nil {
		return BadRegister, NewCompileError(node.Object, "error compiling object part of optional chaining expression").CausedBy(err)
	}

	// 2. Check if the object is null or undefined
	// If so, return undefined immediately (short-circuiting the entire chain)

	// Use efficient nullish check opcode
	isNullishReg := c.regAlloc.Alloc()
	tempRegs = append(tempRegs, isNullishReg)
	c.emitIsNullish(isNullishReg, objectReg, node.Token.Line)

	// If object is NOT nullish, jump to normal property access
	jumpToPropertyAccessPos := c.emitPlaceholderJump(vm.OpJumpIfFalse, isNullishReg, node.Token.Line)

	// Object IS nullish - return undefined using hint register
	c.emitLoadUndefined(hint, node.Token.Line)
	endJumpPos := c.emitPlaceholderJump(vm.OpJump, 0, node.Token.Line)

	// Object is not null/undefined - do normal property access
	c.patchJump(jumpToPropertyAccessPos)

	// 3. Get Property Name
	propertyName := c.extractPropertyName(node.Property)

	// Determine the register for the initial property access result
	// If there's a continuation, we need a temp register; otherwise use hint directly
	propResultReg := hint
	if node.Continuation != nil {
		propResultReg = c.regAlloc.Alloc()
		tempRegs = append(tempRegs, propResultReg)
	}

	// 4. Special case for .length (same as regular member access)
	if propertyName == "length" {
		objectStaticType := node.Object.GetComputedType()
		if objectStaticType != nil {
			widenedObjectType := c.widenedType(objectStaticType)
			_, isArray := widenedObjectType.(*types.ArrayType)
			if isArray || widenedObjectType == types.String {
				c.emitGetLength(propResultReg, objectReg, node.Token.Line)
				// Apply continuation if present - pass objectReg as receiver for method calls
				if node.Continuation != nil {
					_, err := c.compileOptionalContinuationWithReceiver(node.Continuation, propResultReg, objectReg, hint, &tempRegs, node.Token.Line)
					if err != nil {
						return BadRegister, err
					}
				}
				c.patchJump(endJumpPos)
				return hint, nil
			}
		}
	}

	// 5. Check for private field access (ECMAScript # fields)
	if len(propertyName) > 0 && propertyName[0] == '#' {
		// Private field access: obj?.#field
		// Strip the # prefix for storage (internal representation)
		fieldName := propertyName[1:]
		// Use branded key to distinguish private fields with same name in different classes
		brandedKey := c.getPrivateFieldKey(fieldName)
		nameConstIdx := c.chunk.AddConstant(vm.String(brandedKey))
		c.emitGetPrivateField(propResultReg, objectReg, nameConstIdx, node.Token.Line)
	} else {
		// Regular property access
		nameConstIdx := c.chunk.AddConstant(vm.String(propertyName))
		c.emitGetProp(propResultReg, objectReg, nameConstIdx, node.Token.Line)
	}

	// 6. Apply continuation chain if present (e.g., the .c.d in a?.b.c.d)
	// Pass objectReg as the receiver for method calls in the continuation (e.g., a?.b() needs `a` as `this`)
	if node.Continuation != nil {
		_, err := c.compileOptionalContinuationWithReceiver(node.Continuation, propResultReg, objectReg, hint, &tempRegs, node.Token.Line)
		if err != nil {
			return BadRegister, err
		}
	} else {
		// No continuation, propResultReg is already hint
	}

	// 7. Patch the end jump
	c.patchJump(endJumpPos)

	return hint, nil
}

// compileOptionalContinuation compiles a continuation chain from an optional expression.
// The continuation is a nested structure of MemberExpression/IndexExpression/CallExpression
// where the innermost base is nil (a placeholder for the result of the initial ?.access).
// receiverReg is the object that the initial property was accessed from (for this binding in calls).
func (c *Compiler) compileOptionalContinuation(cont parser.Expression, baseReg Register, hint Register, tempRegs *[]Register, line int) (Register, errors.PaseratiError) {
	// Use BadRegister as receiver - the caller can override this with compileOptionalContinuationWithReceiver
	return c.compileOptionalContinuationWithReceiver(cont, baseReg, BadRegister, hint, tempRegs, line)
}

// compileOptionalContinuationWithReceiver compiles a continuation with an explicit receiver for method calls.
func (c *Compiler) compileOptionalContinuationWithReceiver(cont parser.Expression, baseReg Register, receiverReg Register, hint Register, tempRegs *[]Register, line int) (Register, errors.PaseratiError) {
	if cont == nil {
		// No continuation, just move base to hint if different
		if baseReg != hint {
			c.emitMove(hint, baseReg, line)
		}
		return hint, nil
	}

	switch node := cont.(type) {
	case *parser.NonNullExpression:
		// base!: only the checker looks at the assertion
		return c.compileOptionalContinuationWithReceiver(node.Expression, baseReg, receiverReg, hint, tempRegs, line)

	case *parser.MemberExpression:
		// Member access: base.prop
		// First, compile the nested Object (which may be nil or another continuation)
		var objReg Register
		if node.Object == nil {
			// Base case: use the baseReg
			objReg = baseReg
		} else {
			// Recursive case: compile the nested continuation first
			objReg = c.regAlloc.Alloc()
			*tempRegs = append(*tempRegs, objReg)
			_, err := c.compileOptionalContinuationWithReceiver(node.Object, baseReg, receiverReg, objReg, tempRegs, line)
			if err != nil {
				return BadRegister, err
			}
		}

		// Now access the property
		propertyName := c.extractPropertyName(node.Property)
		// Check for private field access (ECMAScript # fields)
		if len(propertyName) > 0 && propertyName[0] == '#' {
			// Private field access: base.#field in continuation
			fieldName := propertyName[1:]
			brandedKey := c.getPrivateFieldKey(fieldName)
			nameConstIdx := c.chunk.AddConstant(vm.String(brandedKey))
			c.emitGetPrivateField(hint, objReg, nameConstIdx, line)
		} else {
			nameConstIdx := c.chunk.AddConstant(vm.String(propertyName))
			c.emitGetProp(hint, objReg, nameConstIdx, line)
		}
		return hint, nil

	case *parser.IndexExpression:
		// Index access: base[index]
		var objReg Register
		if node.Left == nil {
			objReg = baseReg
		} else {
			objReg = c.regAlloc.Alloc()
			*tempRegs = append(*tempRegs, objReg)
			_, err := c.compileOptionalContinuationWithReceiver(node.Left, baseReg, receiverReg, objReg, tempRegs, line)
			if err != nil {
				return BadRegister, err
			}
		}

		// Compile the index expression
		indexReg := c.regAlloc.Alloc()
		*tempRegs = append(*tempRegs, indexReg)
		_, err := c.compileNode(node.Index, indexReg)
		if err != nil {
			return BadRegister, err
		}

		// Emit index access
		c.emitOpCode(vm.OpGetIndex, line)
		c.emitByte(byte(hint))
		c.emitByte(byte(objReg))
		c.emitByte(byte(indexReg))
		return hint, nil

	case *parser.CallExpression:
		// Call: base(args)
		// Every call whose callee is a property access needs *that access's
		// object* as `this`, not just the first call in the continuation - a
		// later call chained onto an earlier call's result (e.g. the second
		// call in `e.code?.replace(a, b).replace(c, d)`) is just as much a
		// method call as the first one. thisCallReceiver tracks the receiver
		// for *this specific* call; the innermost call (Function == nil) is
		// the one exception that still binds to the chain's original
		// receiverReg, since there's no local property access to derive one
		// from at that depth.
		var funcReg Register
		var thisCallReceiver Register = BadRegister
		callee := node.Function
		for {
			// `a?.b!()` calls a.b on a, as `a?.b()` does.
			asserted, ok := callee.(*parser.NonNullExpression)
			if !ok {
				break
			}
			callee = asserted.Expression
		}

		if callee == nil {
			funcReg = baseReg
			thisCallReceiver = receiverReg
		} else if calleeMember, isMember := callee.(*parser.MemberExpression); isMember {
			// Callee is itself a property access (e.g. `.replace` in the
			// second call above) - fetch the property AND keep its object
			// register around to use as this call's receiver.
			objReg := baseReg
			if calleeMember.Object != nil {
				objReg = c.regAlloc.Alloc()
				*tempRegs = append(*tempRegs, objReg)
				_, err := c.compileOptionalContinuationWithReceiver(calleeMember.Object, baseReg, receiverReg, objReg, tempRegs, line)
				if err != nil {
					return BadRegister, err
				}
			}
			funcReg = c.regAlloc.Alloc()
			*tempRegs = append(*tempRegs, funcReg)
			propertyName := c.extractPropertyName(calleeMember.Property)
			if len(propertyName) > 0 && propertyName[0] == '#' {
				fieldName := propertyName[1:]
				brandedKey := c.getPrivateFieldKey(fieldName)
				nameConstIdx := c.chunk.AddConstant(vm.String(brandedKey))
				c.emitGetPrivateField(funcReg, objReg, nameConstIdx, line)
			} else {
				nameConstIdx := c.chunk.AddConstant(vm.String(propertyName))
				c.emitGetProp(funcReg, objReg, nameConstIdx, line)
			}
			thisCallReceiver = objReg
		} else if calleeIndex, isIndex := callee.(*parser.IndexExpression); isIndex {
			// Callee is a computed property access (e.g. `obj?.a()[k]()`) -
			// same idea as the MemberExpression case above.
			objReg := baseReg
			if calleeIndex.Left != nil {
				objReg = c.regAlloc.Alloc()
				*tempRegs = append(*tempRegs, objReg)
				_, err := c.compileOptionalContinuationWithReceiver(calleeIndex.Left, baseReg, receiverReg, objReg, tempRegs, line)
				if err != nil {
					return BadRegister, err
				}
			}
			indexReg := c.regAlloc.Alloc()
			*tempRegs = append(*tempRegs, indexReg)
			_, err := c.compileNode(calleeIndex.Index, indexReg)
			if err != nil {
				return BadRegister, err
			}
			funcReg = c.regAlloc.Alloc()
			*tempRegs = append(*tempRegs, funcReg)
			c.emitOpCode(vm.OpGetIndex, line)
			c.emitByte(byte(funcReg))
			c.emitByte(byte(objReg))
			c.emitByte(byte(indexReg))
			thisCallReceiver = objReg
		} else {
			// Callee isn't a direct property access (e.g. `a?.b()()` - calling
			// the return value of an earlier call directly) - no `this`
			// binding, matching plain-call JS semantics.
			funcReg = c.regAlloc.Alloc()
			*tempRegs = append(*tempRegs, funcReg)
			_, err := c.compileOptionalContinuationWithReceiver(callee, baseReg, receiverReg, funcReg, tempRegs, line)
			if err != nil {
				return BadRegister, err
			}
		}

		// If any argument uses spread syntax (e.g. obj?.method(...args)), the fixed
		// contiguous-register calling convention below can't represent it - the spread's
		// runtime-expanded length isn't known at compile time. Build an arguments array
		// at runtime instead and use the spread call opcodes, mirroring compileMultiSpreadCall.
		if c.hasSpreadArgument(node.Arguments) {
			arrayReg := c.regAlloc.Alloc()
			*tempRegs = append(*tempRegs, arrayReg)

			arrayLiteral := &parser.ArrayLiteral{
				Elements: node.Arguments,
				Token:    node.Token,
			}
			_, err := c.compileArrayLiteral(arrayLiteral, arrayReg)
			if err != nil {
				return BadRegister, err
			}

			if thisCallReceiver != BadRegister {
				c.emitSpreadCallMethod(hint, funcReg, thisCallReceiver, arrayReg, line)
			} else {
				c.emitSpreadCall(hint, funcReg, arrayReg, line)
			}
			return hint, nil
		}

		// Compile arguments
		argCount := len(node.Arguments)
		blockSize := 1 + argCount
		funcCallReg := c.regAlloc.AllocContiguous(blockSize)
		for i := 0; i < blockSize; i++ {
			*tempRegs = append(*tempRegs, funcCallReg+Register(i))
		}

		// Move function to call block
		c.emitMove(funcCallReg, funcReg, line)

		// Compile arguments
		for i, arg := range node.Arguments {
			argReg := funcCallReg + Register(1+i)
			_, err := c.compileNode(arg, argReg)
			if err != nil {
				return BadRegister, err
			}
		}

		// Emit call - use method call whenever this call's callee was a property access
		if thisCallReceiver != BadRegister {
			c.emitCallMethod(hint, funcCallReg, thisCallReceiver, byte(argCount), line)
		} else {
			c.emitCall(hint, funcCallReg, byte(argCount), line)
		}
		return hint, nil

	default:
		return BadRegister, NewCompileError(cont, "unexpected node type in optional chain continuation")
	}
}

func (c *Compiler) compileIndexExpression(node *parser.IndexExpression, hint Register) (Register, errors.PaseratiError) {
	line := parser.GetTokenFromNode(node).Line // Use '[' token line
	if false {
		debugPrintf("")
	}

	// Manage temporary registers with automatic cleanup
	var tempRegs []Register
	defer func() {
		for _, reg := range tempRegs {
			c.regAlloc.Free(reg)
		}
	}()

	// Check if this is super[expr] (not a call)
	if _, isSuper := node.Left.(*parser.SuperExpression); isSuper {
		if err := c.checkSuperPropertyAllowed(node.Left); err != nil {
			return BadRegister, err
		}
		// Super index access: super[expr]
		// This handles property access including getters

		// Compile the index expression
		indexReg := c.regAlloc.Alloc()
		tempRegs = append(tempRegs, indexReg)
		_, err := c.compileNode(node.Index, indexReg)
		if err != nil {
			return BadRegister, NewCompileError(node.Index, "error compiling index part of super index expression").CausedBy(err)
		}

		// Use OpGetSuperComputed to get the property (handles getters correctly)
		c.chunk.WriteOpCode(vm.OpGetSuperComputed, line)
		c.chunk.EmitByte(byte(hint))
		c.chunk.EmitByte(byte(indexReg))

		return hint, nil
	}

	// 1. Compile the expression being indexed (the base: array/object/string)
	// debug disabled
	arrayReg := c.regAlloc.Alloc()
	tempRegs = append(tempRegs, arrayReg)
	_, err := c.compileNode(node.Left, arrayReg)
	if err != nil {
		// debug disabled
		return BadRegister, NewCompileError(node.Left, "error compiling base of index expression").CausedBy(err)
	}

	// 2. Compile the index expression
	// debug disabled
	indexReg := c.regAlloc.Alloc()
	tempRegs = append(tempRegs, indexReg)
	_, err = c.compileNode(node.Index, indexReg)
	if err != nil {
		// debug disabled
		return BadRegister, NewCompileError(node.Index, "error compiling index part of index expression").CausedBy(err)
	}
	// <<< DEBUG INDEX RESULT >>>
	// debug disabled

	// debug disabled

	// 3. Emit OpGetIndex using hint as destination
	// debug disabled
	c.emitOpCode(vm.OpGetIndex, line)
	c.emitByte(byte(hint))
	c.emitByte(byte(arrayReg))
	c.emitByte(byte(indexReg))

	// debug disabled
	return hint, nil
}

// updateIdentInfo describes the identifier lvalue of an update expression.
//
// It is a NAMED type because storeToLvalue receives it as an interface{} and
// type-asserts it back. That assertion is structural, so while this was an
// anonymous struct, adding a field to it compiled cleanly and then panicked at
// run time in a caller that never mentioned the new field. Naming it makes the
// two sites share one definition instead of agreeing by coincidence.
type updateIdentInfo struct {
	targetReg    Register
	isUpvalue    bool
	upvalueIndex uint16 // 16-bit to support large closures (up to 65535 upvalues)
	isGlobal     bool
	globalIndex  uint16
	// A spilled local has no register at all: Symbol.Register is left at its
	// zero value, which aliases R0. Reading .Register without checking this
	// first is what made `c++` on a spilled local update R0, leaving c unchanged
	// and the expression evaluating to NaN.
	isSpilled  bool
	spillIndex uint16
	// Direct eval code updating a binding of its caller (a caller local or
	// caller upvalue): the new value is written back to the caller.
	isCaller        bool
	callerIndex     int
	callerIsUpvalue bool
}

func (c *Compiler) compileUpdateExpression(node *parser.UpdateExpression, hint Register) (Register, errors.PaseratiError) {
	if inner := parser.UnwrapTypeAssertions(node.Argument); inner != node.Argument {
		unwrapped := *node
		unwrapped.Argument = inner
		return c.compileUpdateExpression(&unwrapped, hint)
	}
	line := node.Token.Line

	// Manage temporary registers with automatic cleanup
	var tempRegs []Register
	defer func() {
		for _, reg := range tempRegs {
			c.regAlloc.Free(reg)
		}
	}()

	// Define types for different lvalue kinds
	type lvalueType int
	const (
		lvalueIdentifier lvalueType = iota
		lvalueMemberExpr
		lvalueIndexExpr
		lvalueWithProperty // For identifiers inside with blocks
	)

	var lvalueKind lvalueType
	var currentValueReg Register // Register holding the current value before increment/decrement

	// Information needed for storing back to different lvalue types
	var identInfo updateIdentInfo
	var memberInfo struct {
		objectReg      Register
		nameConstIdx   uint16
		isPrivateField bool
	}
	var indexInfo struct {
		arrayReg Register
		indexReg Register
	}
	// Information for with-property lvalue (captures binding BEFORE loading value)
	var withInfo struct {
		nameConstIdx uint16
		localReg     Register // 255 means no local fallback
		bindingReg   Register // Pre-resolved binding index
	}

	// Namespace property: rewrite `++X` (where X is a namespace export) into
	// `++<ns>.X` and reuse the MemberExpression update path.
	if ident, ok := node.Argument.(*parser.Identifier); ok {
		if sym, _, found := c.currentSymbolTable.Resolve(ident.Value); found && sym.IsNamespaceProperty {
			rewritten := *node
			rewritten.Argument = &parser.MemberExpression{
				Token:  ident.Token,
				Object: sym.NamespaceAccess,
				Property: &parser.Identifier{
					Token: ident.Token,
					Value: ident.Value,
				},
			}
			return c.compileUpdateExpression(&rewritten, hint)
		}
	}

	// 1. Determine lvalue type and load current value
	switch argNode := node.Argument.(type) {
	case *parser.Identifier:
		// First check if we're inside a with block - use Reference semantics with binding capture
		withPropInfo := c.getWithPropertyInfo(argNode)
		if withPropInfo.UseWithProperty {
			lvalueKind = lvalueWithProperty
			withInfo.nameConstIdx = c.chunk.AddConstant(vm.String(argNode.Value))

			if withPropInfo.HasLocalFallback {
				withInfo.localReg = withPropInfo.LocalReg
			} else {
				withInfo.localReg = 255 // Sentinel: no local, fall back to global
			}

			// Capture the binding BEFORE loading the value (required by ECMAScript spec for Reference semantics)
			// This determines whether to use with-object or local at the START of the update operation
			withInfo.bindingReg = c.regAlloc.Alloc()
			tempRegs = append(tempRegs, withInfo.bindingReg)
			c.emitResolveWithBinding(withInfo.bindingReg, int(withInfo.nameConstIdx), withInfo.localReg, line)

			// Now load the current value using OpGetWithByBinding
			// This uses the pre-resolved binding and does NOT re-check unscopables
			// (unscopables was already checked once during OpResolveWithBinding)
			currentValueReg = c.regAlloc.Alloc()
			tempRegs = append(tempRegs, currentValueReg)
			c.emitGetWithByBinding(currentValueReg, int(withInfo.nameConstIdx), withInfo.localReg, withInfo.bindingReg, line)
		} else {
			lvalueKind = lvalueIdentifier
			// Resolve identifier and determine if local or upvalue
			symbolRef, definingTable, found := c.currentSymbolTable.Resolve(argNode.Value)
			if !found && c.isImportBinding(argNode.Value) {
				// Import bindings are immutable. The old value is read first,
				// which throws in the binding's dead zone.
				if _, err := c.compileNode(argNode, hint); err != nil {
					return BadRegister, err
				}
				c.emitConstAssignmentError(argNode.Value, line)
				return hint, nil
			} else if idx, isUp, ok := c.unresolvedCallerBinding(argNode.Value, found); ok {
				identInfo.isCaller, identInfo.callerIndex, identInfo.callerIsUpvalue = true, idx, isUp
				identInfo.targetReg = nilRegister
				currentValueReg = c.regAlloc.Alloc()
				tempRegs = append(tempRegs, currentValueReg)
				c.emitGetCallerBinding(currentValueReg, idx, isUp, line)
			} else if found && symbolRef.IsCallerLocal && c.callerScopeDesc != nil {
				// A caller binding pre-loaded into this eval's register:
				// refresh it, then write the result back (storeToLvalue).
				identInfo.isCaller, identInfo.callerIndex, identInfo.callerIsUpvalue = true, symbolRef.CallerLocalIndex, symbolRef.IsCallerUpvalue
				identInfo.targetReg = symbolRef.Register
				c.emitGetCallerBinding(symbolRef.Register, symbolRef.CallerLocalIndex, symbolRef.IsCallerUpvalue, line)
				currentValueReg = symbolRef.Register
			} else if !found {
				// Variable not found in symbol table
				// In JavaScript mode, treat as potential global variable (will throw ReferenceError at runtime if doesn't exist)
				// In TypeScript mode, this is a compile error
				// For now, treat as global and let runtime handle it. The key must
				// agree with the read side (compileIdentifier) for a module's own
				// not-yet-compiled top-level binding - see unresolvedGlobalKey (#192).
				globalIdx := c.GetOrAssignGlobalIndex(c.unresolvedGlobalKey(argNode.Value))
				identInfo.isGlobal = true
				identInfo.globalIndex = globalIdx
				currentValueReg = c.regAlloc.Alloc()
				tempRegs = append(tempRegs, currentValueReg)
				c.emitGetGlobal(currentValueReg, globalIdx, line)
			} else if symbolRef.IsConst {
				// Cannot update a const variable - emit TypeError
				c.emitConstAssignmentError(argNode.Value, line)
				return hint, nil
			} else if symbolRef.IsGlobal {
				// Global variable: Load current value with OpGetGlobal
				identInfo.isGlobal = true
				identInfo.globalIndex = symbolRef.GlobalIndex
				currentValueReg = c.regAlloc.Alloc()
				tempRegs = append(tempRegs, currentValueReg)
				c.emitGetGlobal(currentValueReg, symbolRef.GlobalIndex, line)
			} else if definingTable == c.currentSymbolTable {
				// Local variable in current scope
				identInfo.isUpvalue = false
				identInfo.isGlobal = false
				if symbolRef.IsSpilled {
					identInfo.isSpilled = true
					identInfo.spillIndex = symbolRef.SpillIndex
					currentValueReg = c.regAlloc.Alloc()
					tempRegs = append(tempRegs, currentValueReg)
					c.emitLoadSpill(currentValueReg, symbolRef.SpillIndex, line)
				} else {
					identInfo.targetReg = symbolRef.Register
					currentValueReg = identInfo.targetReg // Current value is already in targetReg
				}
			} else if c.enclosing != nil && c.isDefinedInEnclosingCompiler(definingTable) {
				// Variable defined in outer function: treat as upvalue
				identInfo.isUpvalue = true
				identInfo.isGlobal = false
				identInfo.upvalueIndex = c.addFreeSymbol(node, &symbolRef)
				currentValueReg = c.regAlloc.Alloc()
				tempRegs = append(tempRegs, currentValueReg)
				c.emitLoadFree(currentValueReg, identInfo.upvalueIndex, line)
			} else {
				// Variable in outer block scope of same function (or at top level): access directly via register
				identInfo.isUpvalue = false
				identInfo.isGlobal = false
				if symbolRef.IsSpilled {
					identInfo.isSpilled = true
					identInfo.spillIndex = symbolRef.SpillIndex
					currentValueReg = c.regAlloc.Alloc()
					tempRegs = append(tempRegs, currentValueReg)
					c.emitLoadSpill(currentValueReg, symbolRef.SpillIndex, line)
				} else {
					identInfo.targetReg = symbolRef.Register
					currentValueReg = identInfo.targetReg // Current value is already in targetReg
				}
			}
		}

	case *parser.MemberExpression:
		lvalueKind = lvalueMemberExpr
		// Compile the object part
		objectReg := c.regAlloc.Alloc()
		tempRegs = append(tempRegs, objectReg)
		_, err := c.compileNode(argNode.Object, objectReg)
		if err != nil {
			return BadRegister, NewCompileError(argNode.Object, "error compiling object part of member expression").CausedBy(err)
		}
		memberInfo.objectReg = objectReg

		// Get property name (handle both identifiers and computed properties)
		propName := c.extractPropertyName(argNode.Property)

		// Check if this is a private field
		if len(propName) > 0 && propName[0] == '#' {
			// Private field - strip the # and set flag
			fieldName := propName[1:]
			// Use branded key to distinguish private fields with same name in different classes
			brandedKey := c.getPrivateFieldKey(fieldName)
			memberInfo.nameConstIdx = c.chunk.AddConstant(vm.String(brandedKey))
			memberInfo.isPrivateField = true
		} else {
			memberInfo.nameConstIdx = c.chunk.AddConstant(vm.String(propName))
			memberInfo.isPrivateField = false
		}

		// Load current property value
		currentValueReg = c.regAlloc.Alloc()
		tempRegs = append(tempRegs, currentValueReg)
		if memberInfo.isPrivateField {
			c.emitGetPrivateField(currentValueReg, memberInfo.objectReg, memberInfo.nameConstIdx, line)
		} else {
			c.emitGetProp(currentValueReg, memberInfo.objectReg, memberInfo.nameConstIdx, line)
		}

	case *parser.IndexExpression:
		// Check for super indexed update (++super[expr] or super[expr]++)
		if _, isSuper := argNode.Left.(*parser.SuperExpression); isSuper {
			// Super indexed update requires special handling
			// Step 1: Capture super base FIRST (before key evaluation)
			baseReg := c.regAlloc.Alloc()
			tempRegs = append(tempRegs, baseReg)
			c.chunk.WriteOpCode(vm.OpLoadSuper, line)
			c.chunk.EmitByte(byte(baseReg))

			// Step 2: Compile the index expression
			keyReg := c.regAlloc.Alloc()
			tempRegs = append(tempRegs, keyReg)
			_, err := c.compileNode(argNode.Index, keyReg)
			if err != nil {
				return BadRegister, NewCompileError(argNode.Index, "error compiling index part of super index expression").CausedBy(err)
			}

			// Step 3: Read current value using OpGetSuperComputed
			currentValueReg = c.regAlloc.Alloc()
			tempRegs = append(tempRegs, currentValueReg)
			c.chunk.WriteOpCode(vm.OpGetSuperComputed, line)
			c.chunk.EmitByte(byte(currentValueReg))
			c.chunk.EmitByte(byte(keyReg))

			// Step 4: Convert to numeric
			numericValueReg := c.regAlloc.Alloc()
			tempRegs = append(tempRegs, numericValueReg)
			c.emitToNumeric(numericValueReg, currentValueReg, line)

			// Step 5: Load constant 1
			constOneReg := c.regAlloc.Alloc()
			tempRegs = append(tempRegs, constOneReg)
			c.emitLoadNumericOne(constOneReg, numericValueReg, line)

			// Step 6: Perform increment/decrement
			if node.Prefix {
				// Prefix: ++super[key] or --super[key]
				switch node.Operator {
				case "++":
					c.emitAdd(numericValueReg, numericValueReg, constOneReg, line)
				case "--":
					c.emitSubtract(numericValueReg, numericValueReg, constOneReg, line)
				}
				// Store back using captured super base
				c.chunk.WriteOpCode(vm.OpSetSuperComputedWithBase, line)
				c.chunk.EmitByte(byte(baseReg))
				c.chunk.EmitByte(byte(keyReg))
				c.chunk.EmitByte(byte(numericValueReg))
				// Result is the new value
				c.emitMove(hint, numericValueReg, line)
			} else {
				// Postfix: super[key]++ or super[key]--
				// Save original value
				c.emitMove(hint, numericValueReg, line)
				// Increment/decrement
				switch node.Operator {
				case "++":
					c.emitAdd(numericValueReg, numericValueReg, constOneReg, line)
				case "--":
					c.emitSubtract(numericValueReg, numericValueReg, constOneReg, line)
				}
				// Store back using captured super base
				c.chunk.WriteOpCode(vm.OpSetSuperComputedWithBase, line)
				c.chunk.EmitByte(byte(baseReg))
				c.chunk.EmitByte(byte(keyReg))
				c.chunk.EmitByte(byte(numericValueReg))
				// Result is the original value (already in hint)
			}
			return hint, nil
		}

		lvalueKind = lvalueIndexExpr
		// Compile array expression
		arrayReg := c.regAlloc.Alloc()
		tempRegs = append(tempRegs, arrayReg)
		_, err := c.compileNode(argNode.Left, arrayReg)
		if err != nil {
			return BadRegister, NewCompileError(argNode.Left, "error compiling array part of index expression").CausedBy(err)
		}
		indexInfo.arrayReg = arrayReg

		// Compile index expression
		indexReg := c.regAlloc.Alloc()
		tempRegs = append(tempRegs, indexReg)
		_, err = c.compileNode(argNode.Index, indexReg)
		if err != nil {
			return BadRegister, NewCompileError(argNode.Index, "error compiling index part of index expression").CausedBy(err)
		}
		indexInfo.indexReg = indexReg

		// Load the current value at the index
		currentValueReg = c.regAlloc.Alloc()
		tempRegs = append(tempRegs, currentValueReg)
		c.emitOpCode(vm.OpGetIndex, line)
		c.emitByte(byte(currentValueReg))
		c.emitByte(byte(indexInfo.arrayReg))
		c.emitByte(byte(indexInfo.indexReg))

	default:
		return BadRegister, NewCompileError(node, fmt.Sprintf("invalid target for %s: expected identifier, member expression, or index expression, got %T", node.Operator, node.Argument))
	}

	// Fast path: a local variable lvalue lives directly in a register, so the
	// whole ToNumeric + LoadNumericOne + Add + store-back + result-move sequence
	// collapses into a single fused opcode. The opcode performs ToNumeric
	// internally (handling BigInt and coercion), so no compile-time type info is
	// required. dest (hint) differs from targetReg for any result-used context,
	// which is what postfix correctness needs.
	if lvalueKind == lvalueIdentifier && !identInfo.isUpvalue && !identInfo.isGlobal && !identInfo.isCaller {
		var op vm.OpCode
		switch {
		case node.Operator == "++" && node.Prefix:
			op = vm.OpIncPre
		case node.Operator == "++" && !node.Prefix:
			op = vm.OpIncPost
		case node.Operator == "--" && node.Prefix:
			op = vm.OpDecPre
		default: // "--" && postfix
			op = vm.OpDecPost
		}
		// A spilled local has no register to update in place. Its current value is
		// already loaded into currentValueReg above, so the fused opcode still
		// applies — it just has to be written back to the slot afterwards rather
		// than being the variable itself.
		if identInfo.isSpilled {
			c.emitFusedUpdate(op, hint, currentValueReg, line)
			c.emitStoreSpill(identInfo.spillIndex, currentValueReg, line)
			return hint, nil
		}
		c.emitFusedUpdate(op, hint, identInfo.targetReg, line)
		return hint, nil
	}

	// 2. Check if operand is BigInt (needs special handling)
	// For BigInt, we don't convert to number - we use BigInt arithmetic
	// For other types, convert to number via ToNumeric (preserves BigInt at runtime)
	argType := node.Argument.GetComputedType()
	isBigInt := argType != nil && argType == types.BigInt

	var numericValueReg Register
	if isBigInt {
		// BigInt: use current value as-is (no conversion)
		numericValueReg = currentValueReg
	} else {
		// Type unknown or not BigInt: use ToNumeric which preserves BigInt at runtime
		// and converts other types (boolean, null, undefined, string) to Number
		numericValueReg = c.regAlloc.Alloc()
		tempRegs = append(tempRegs, numericValueReg)
		c.emitToNumeric(numericValueReg, currentValueReg, line)
	}

	// 3. Load constant 1 (or 1n for BigInt)
	constOneReg := c.regAlloc.Alloc()
	tempRegs = append(tempRegs, constOneReg)
	if isBigInt {
		// Type known to be BigInt at compile time: use BigInt(1) constant
		bigIntOne := big.NewInt(1)
		constOneIdx := c.chunk.AddConstant(vm.NewBigInt(bigIntOne))
		c.emitLoadConstant(constOneReg, constOneIdx, line)
	} else {
		// Type unknown: use OpLoadNumericOne to dynamically load 1 or 1n based on runtime type
		c.emitLoadNumericOne(constOneReg, numericValueReg, line)
	}

	// Helper to store back to lvalue, handling with-property specially
	storeBack := func(valueReg Register) {
		if lvalueKind == lvalueWithProperty {
			// Use pre-resolved binding for proper Reference semantics
			c.emitSetWithByBinding(int(withInfo.nameConstIdx), valueReg, withInfo.localReg, withInfo.bindingReg, line)
		} else {
			c.storeToLvalue(int(lvalueKind), identInfo, memberInfo, indexInfo, valueReg, line)
		}
	}

	// 4. Perform Pre/Post logic using hint as result register
	if node.Prefix {
		// Prefix (++x or --x):
		// a. Operate: numericValueReg = numericValueReg +/- constOneReg
		switch node.Operator {
		case "++":
			c.emitAdd(numericValueReg, numericValueReg, constOneReg, line)
		case "--":
			c.emitSubtract(numericValueReg, numericValueReg, constOneReg, line)
		}
		// b. Store back to lvalue (now holds incremented number)
		storeBack(numericValueReg)
		// c. Result of expression is the *new* value - move to hint
		c.emitMove(hint, numericValueReg, line)

	} else {
		// Postfix (x++ or x--):
		// a. Save original numeric value: hint = numericValueReg (NOT currentValueReg!)
		c.emitMove(hint, numericValueReg, line)
		// b. Operate: numericValueReg = numericValueReg +/- constOneReg
		switch node.Operator {
		case "++":
			c.emitAdd(numericValueReg, numericValueReg, constOneReg, line)
		case "--":
			c.emitSubtract(numericValueReg, numericValueReg, constOneReg, line)
		}
		// c. Store back to lvalue (now holds incremented number)
		storeBack(numericValueReg)
		// d. Result of expression is the *original* numeric value (already in hint)
	}

	return hint, nil
}

// compileTernaryExpression compiles condition ? consequence : alternative
func (c *Compiler) compileTernaryExpression(node *parser.TernaryExpression, hint Register) (Register, errors.PaseratiError) {
	// conditionReg is freed immediately after its one use (the conditional
	// jump below) instead of being held live through the consequence/
	// alternative - without this, a chain of nested ternaries
	// (a ? b : c ? d : e ? ...) pins one register per level for the whole
	// nested chain, the same class of bug as the nested-if case in
	// paserati#426. condFreed guards the fallback defer (for the
	// early-return error path below, before the jump is even emitted)
	// against double-freeing.
	conditionReg := c.regAlloc.Alloc()
	condFreed := false
	defer func() {
		if !condFreed {
			c.regAlloc.Free(conditionReg)
		}
	}()

	// 1. Compile condition (not in tail position)
	oldTailPos := c.inTailPosition
	c.inTailPosition = false
	_, err := c.compileNode(node.Condition, conditionReg)
	c.inTailPosition = oldTailPos
	if err != nil {
		return BadRegister, err
	}

	// 2. Jump if false
	jumpFalsePos := c.emitPlaceholderJump(vm.OpJumpIfFalse, conditionReg, node.Token.Line)
	c.regAlloc.Free(conditionReg)
	condFreed = true

	// --- Consequence Path ---
	// 3. Compile consequence directly to hint (may be in tail position)
	_, err = c.compileNode(node.Consequence, hint)
	if err != nil {
		return BadRegister, err
	}

	// 4. Jump over alternative
	jumpEndPos := c.emitPlaceholderJump(vm.OpJump, 0, node.Token.Line)

	// --- Alternative Path ---
	// 5. Patch jumpFalse
	c.patchJump(jumpFalsePos)

	// 6. Compile alternative directly to hint (may be in tail position)
	_, err = c.compileNode(node.Alternative, hint)
	if err != nil {
		return BadRegister, err
	}

	// --- End ---
	// 7. Patch jumpEnd
	c.patchJump(jumpEndPos)

	// Regardless of path, hint now holds the correct value
	return hint, nil
}

// simpleLocalRegister returns the register holding a plain, already-materialized
// local/param variable read, so a consumer can use it directly as an operand
// instead of allocating a temp and emitting OpMove. It deliberately fires ONLY
// for the safe subset (no TDZ check needed, no with-block, no spill/global/upvalue/
// namespace/caller-local/eval complications) — every other case falls back to the
// normal compileNode path. Part of the destination-driven codegen prototype.
func (c *Compiler) simpleLocalRegister(node parser.Expression) (Register, bool) {
	id, ok := node.(*parser.Identifier)
	if !ok || id.Value == "arguments" {
		return 0, false
	}
	if c.currentFuncWithDepth > 0 || c.withBlockDepth > 0 || c.inDefaultParamScope || c.callerScopeDesc != nil {
		return 0, false
	}
	sym, definingTable, found := c.currentSymbolTable.Resolve(id.Value)
	if !found {
		return 0, false
	}
	if sym.IsGlobal || sym.IsSpilled || sym.IsCallerLocal || sym.IsNamespaceProperty || sym.IsTDZ {
		return 0, false
	}
	if sym.Register == nilRegister {
		return 0, false
	}
	// If it lives in an enclosing *function* it's an upvalue (needs OpLoadFree),
	// not a directly-addressable register. Outer block scopes of the same function
	// are fine (direct register access).
	if definingTable != c.currentSymbolTable && c.enclosing != nil && c.isDefinedInEnclosingCompiler(definingTable) {
		return 0, false
	}
	return sym.Register, true
}

// isSideEffectFreeOperand reports whether evaluating node cannot mutate any
// variable. Used to decide when reading the LEFT operand directly is safe: the
// left value must not change between its (logical) evaluation and the operator.
func isSideEffectFreeOperand(node parser.Expression) bool {
	switch node.(type) {
	case *parser.Identifier, *parser.NumberLiteral, *parser.StringLiteral,
		*parser.BooleanLiteral, *parser.NullLiteral, *parser.UndefinedLiteral,
		*parser.BigIntLiteral:
		return true
	}
	return false
}

// emitStandardBinaryOp emits the three-address instruction for a non-logical
// binary operator. Returns false if the operator has no standard encoding.
func (c *Compiler) emitStandardBinaryOp(op string, dest, left, right Register, line int) bool {
	switch op {
	// Arithmetic
	case "+":
		c.emitAdd(dest, left, right, line)
	case "-":
		c.emitSubtract(dest, left, right, line)
	case "*":
		c.emitMultiply(dest, left, right, line)
	case "/":
		c.emitDivide(dest, left, right, line)
	case "%":
		c.emitRemainder(dest, left, right, line)
	case "**":
		c.emitExponent(dest, left, right, line)

	// Comparison
	case "<=":
		c.emitLessEqual(dest, left, right, line)
	case ">=":
		c.emitGreaterEqual(dest, left, right, line)
	case "==":
		c.emitEqual(dest, left, right, line)
	case "!=":
		c.emitNotEqual(dest, left, right, line)
	case "<":
		c.emitLess(dest, left, right, line)
	case ">":
		c.emitGreater(dest, left, right, line)
	case "in":
		c.emitIn(dest, left, right, line)
	case "instanceof":
		c.emitInstanceof(dest, left, right, line)
	case "===":
		c.emitStrictEqual(dest, left, right, line)
	case "!==":
		c.emitStrictNotEqual(dest, left, right, line)

	// Bitwise & shift
	case "&":
		c.emitBitwiseAnd(dest, left, right, line)
	case "|":
		c.emitBitwiseOr(dest, left, right, line)
	case "^":
		c.emitBitwiseXor(dest, left, right, line)
	case "<<":
		c.emitShiftLeft(dest, left, right, line)
	case ">>":
		c.emitShiftRight(dest, left, right, line)
	case ">>>":
		c.emitUnsignedShiftRight(dest, left, right, line)

	default:
		return false
	}
	return true
}

// foldableChainLink reports whether n, sitting as the LEFT operand of an
// enclosing left-associative binary expression, compiles through the plain
// "evaluate left, evaluate right, emit one three-address op" path of
// compileInfixExpression. Only those nodes may be flattened into an iterative
// fold; every other shape (logical operators, comma, the null/undefined
// comparison peepholes, private-field `in`) has bespoke codegen and has to keep
// going through the recursive path.
func (c *Compiler) foldableChainLink(n *parser.InfixExpression) bool {
	switch n.Operator {
	case "+", "-", "*", "/", "%", "**",
		"<=", ">=", "==", "!=", "<", ">", "in", "instanceof", "===", "!==",
		"&", "|", "^", "<<", ">>", ">>>":
	default:
		return false
	}
	if n.Operator == "===" || n.Operator == "!==" {
		if isNullLiteral(n.Left) || c.isUnshadowedUndefinedLiteral(n.Left) ||
			isNullLiteral(n.Right) || c.isUnshadowedUndefinedLiteral(n.Right) {
			return false
		}
	}
	if n.Operator == "in" {
		if _, ok := n.Left.(*parser.PrivateIdentifier); ok {
			return false
		}
	}
	return true
}

// compileInfixChain compiles a left-associative run of standard binary
// operators (`a + b + c + ...`, `a * b - c`, ...) as an iterative left fold
// through a single accumulator register.
//
// The recursive path allocates a register for each level's left operand
// *before* descending into that operand, and can only free it once the whole
// recursive call returns, so for an N-term chain all N registers are live at
// once when the recursion bottoms out. With 256 registers per function that
// made chains past ~250 terms fail to compile at all, even though real source
// produces them (issue #121). Folding iteratively keeps register use constant
// no matter how long the chain is, while emitting the same instructions.
func (c *Compiler) compileInfixChain(node *parser.InfixExpression, hint Register) (Register, errors.PaseratiError) {
	// Flatten the left spine. chain[0] is the outermost (last-executed) step.
	chain := []*parser.InfixExpression{node}
	for {
		left, ok := chain[len(chain)-1].Left.(*parser.InfixExpression)
		if !ok || !c.foldableChainLink(left) {
			break
		}
		chain = append(chain, left)
	}

	acc := c.regAlloc.Alloc()
	defer c.regAlloc.Free(acc)

	// Innermost step first; its left operand seeds the accumulator.
	for i := len(chain) - 1; i >= 0; i-- {
		step := chain[i]
		line := step.Token.Line

		// Every step but the first takes the accumulator as its left operand.
		leftReg := acc
		if i == len(chain)-1 {
			// Seed step: same destination-driven read as the two-operand path.
			// A plain local can be used in place, but only when the operand
			// evaluated after it cannot mutate it before the operator reads it.
			// The guard is on this step's right operand alone: once this step
			// emits, the value lives in acc and later terms cannot disturb it.
			if reg, ok := c.simpleLocalRegister(step.Left); ok && isSideEffectFreeOperand(step.Right) {
				leftReg = reg
			} else if _, err := c.compileNode(step.Left, acc); err != nil {
				return BadRegister, err
			}
		}

		var rightReg Register
		rightIsTemp := false
		if reg, ok := c.simpleLocalRegister(step.Right); ok {
			rightReg = reg
		} else {
			rightReg = c.regAlloc.Alloc()
			rightIsTemp = true
			if _, err := c.compileNode(step.Right, rightReg); err != nil {
				c.regAlloc.Free(rightReg)
				return BadRegister, err
			}
		}

		// Only the outermost step writes the caller's destination: hint may
		// alias a live local that later terms still read, so it must not hold
		// intermediate results.
		dest := acc
		if i == 0 {
			dest = hint
		}
		known := c.emitStandardBinaryOp(step.Operator, dest, leftReg, rightReg, line)
		if rightIsTemp {
			// Freed per step rather than deferred: deferring would keep one
			// register live per chain element and reintroduce issue #121.
			c.regAlloc.Free(rightReg)
		}
		if !known {
			return BadRegister, NewCompileError(step, fmt.Sprintf("unknown standard infix operator '%s'", step.Operator))
		}
	}
	return hint, nil
}

// compileCommaChain compiles a left-associative run of comma expressions
// (`a, b, c, ...`) by evaluating each operand in sequence, discarding every
// result but the last. The naive recursive path (compile the two-operand
// comma case, recursing into node.Left - itself another comma
// InfixExpression for a long chain - *before* the recursive call returns)
// holds one register live per chain element until the whole recursion
// unwinds, exhausting the 255-register allocator on long chains: exactly
// issue #121's pattern, just reached through the comma operator instead of
// arithmetic (issue #242). Unlike compileInfixChain there's no accumulator
// to fold - comma has no operator to apply - so every discarded term can
// share one scratch register and only the last term's result is kept.
//
// This only bounds *register* use to O(1); flattenCommaExpression itself
// recurses down node.Left's spine to build terms, so it still costs one Go
// stack frame per chain element (fine well past any register-driven limit
// - it's ordinary Go recursion over a flat list, not VM state - but worth
// noting since it's the one place this fix isn't literally constant-space).
func (c *Compiler) compileCommaChain(node *parser.InfixExpression, hint Register) (Register, errors.PaseratiError) {
	terms := flattenCommaExpression(node)

	// Only the last term is in tail position; every earlier one is a
	// discarded side effect and must not be treated as a tail call.
	oldTailPos := c.inTailPosition
	defer func() { c.inTailPosition = oldTailPos }()

	scratch := c.regAlloc.Alloc()
	defer c.regAlloc.Free(scratch)

	for i, term := range terms {
		last := i == len(terms)-1
		c.inTailPosition = oldTailPos && last
		dest := scratch
		if last {
			// The final term writes the caller's destination directly -
			// no separate temp-then-move needed.
			dest = hint
		}
		if _, err := c.compileNode(term, dest); err != nil {
			return BadRegister, err
		}
	}
	return hint, nil
}

// compileLogicalChain compiles a left-associative run of the *same* logical
// operator (`a && b && c && ...`) as an iterative fold into one accumulator,
// for the same reason as compileInfixChain: the recursive path burns a register
// per chain element and blows the 256-register budget (issue #121). Each step
// short-circuits by jumping straight to the single move that publishes the
// accumulator into the destination.
//
// Only runs of one operator may be folded. Mixing them is unsound with a flat
// jump-to-end: in `(a && b) || c` a falsey `a` short-circuits the `&&`, but the
// `||` must then still evaluate `c`, whereas a shared exit would yield `a`.
func (c *Compiler) compileLogicalChain(node *parser.InfixExpression, hint Register) (Register, errors.PaseratiError) {
	op := node.Operator

	// Flatten the left spine of same-operator nodes, then reverse into
	// evaluation order.
	terms := []parser.Expression{node.Right}
	cur := node
	for {
		left, ok := cur.Left.(*parser.InfixExpression)
		if !ok || left.Operator != op {
			break
		}
		terms = append(terms, left.Right)
		cur = left
	}
	terms = append(terms, cur.Left)
	for i, j := 0, len(terms)-1; i < j; i, j = i+1, j-1 {
		terms[i], terms[j] = terms[j], terms[i]
	}

	// Every short-circuit exit lands on the trailing move. Patching runs from a
	// defer as well so that an error return can never leave a 0xFFFF
	// placeholder offset behind in the chunk.
	var exits []int
	patched := false
	patchExits := func() {
		if patched {
			return
		}
		patched = true
		for _, pos := range exits {
			c.patchJump(pos)
		}
	}
	defer patchExits()

	acc := c.regAlloc.Alloc()
	defer c.regAlloc.Free(acc)

	line := node.Token.Line
	oldTailPos := c.inTailPosition
	defer func() { c.inTailPosition = oldTailPos }()

	for i, term := range terms {
		// Only the last term stays in tail position; every earlier one is
		// followed by at least the accumulator move.
		c.inTailPosition = oldTailPos && i == len(terms)-1
		if _, err := c.compileNode(term, acc); err != nil {
			return BadRegister, err
		}
		if i == len(terms)-1 {
			break
		}
		switch op {
		case "&&":
			// Falsey short-circuits; acc already holds the result.
			exits = append(exits, c.emitPlaceholderJump(vm.OpJumpIfFalse, acc, line))
		case "||":
			// There is no OpJumpIfTrue, so hop over an unconditional exit.
			skip := c.emitPlaceholderJump(vm.OpJumpIfFalse, acc, line)
			exits = append(exits, c.emitPlaceholderJump(vm.OpJump, 0, line))
			c.patchJump(skip)
		case "??":
			// Nullish continues to the next term; anything else short-circuits.
			skip := c.emitPlaceholderJump(vm.OpJumpIfNullish, acc, line)
			exits = append(exits, c.emitPlaceholderJump(vm.OpJump, 0, line))
			c.patchJump(skip)
		}
	}

	patchExits()
	c.emitMove(hint, acc, line)
	return hint, nil
}

func (c *Compiler) compileInfixExpression(node *parser.InfixExpression, hint Register) (Register, errors.PaseratiError) {
	line := node.Token.Line // Use operator token line number

	// --- Standard binary operators (arithmetic, comparison, bitwise, shift) ---
	if node.Operator != "&&" && node.Operator != "||" && node.Operator != "??" {
		// Manage temporary registers with automatic cleanup
		var tempRegs []Register
		defer func() {
			for _, reg := range tempRegs {
				c.regAlloc.Free(reg)
			}
		}()

		// --- OPTIMIZATION: Special handling for null/undefined comparisons ---
		if node.Operator == "===" || node.Operator == "!==" {
			// Check if one operand is a null or undefined literal
			leftIsNull := isNullLiteral(node.Left)
			leftIsUndefined := c.isUnshadowedUndefinedLiteral(node.Left)
			rightIsNull := isNullLiteral(node.Right)
			rightIsUndefined := c.isUnshadowedUndefinedLiteral(node.Right)

			if leftIsNull || leftIsUndefined || rightIsNull || rightIsUndefined {
				// One side is null/undefined literal - use efficient opcodes!
				var valueReg Register
				var err errors.PaseratiError
				var isNullCheck bool

				if leftIsNull || leftIsUndefined {
					// Compile the non-literal side (right)
					valueReg = c.regAlloc.Alloc()
					tempRegs = append(tempRegs, valueReg)
					_, err = c.compileNode(node.Right, valueReg)
					isNullCheck = leftIsNull
				} else {
					// Compile the non-literal side (left)
					valueReg = c.regAlloc.Alloc()
					tempRegs = append(tempRegs, valueReg)
					_, err = c.compileNode(node.Left, valueReg)
					isNullCheck = rightIsNull
				}

				if err != nil {
					return BadRegister, err
				}

				if isNullCheck {
					c.emitIsNull(hint, valueReg, line)
				} else {
					c.emitIsUndefined(hint, valueReg, line)
				}

				// If this is !== (strict not equal), we need to negate the result
				if node.Operator == "!==" {
					c.emitNot(hint, hint, line)
				}

				return hint, nil
			}
		}

		// --- SPECIAL: Private field presence check: #field in obj ---
		if node.Operator == "in" {
			if privIdent, ok := node.Left.(*parser.PrivateIdentifier); ok {
				// Get field name (without # prefix for storage)
				fieldName := privIdent.Value
				if len(fieldName) > 0 && fieldName[0] == '#' {
					fieldName = fieldName[1:]
				}
				// Use branded key to distinguish private fields with same name in different classes
				brandedKey := c.getPrivateFieldKey(fieldName)
				nameIdx := c.chunk.AddConstant(vm.String(brandedKey))

				// Compile the right side (object)
				objReg := c.regAlloc.Alloc()
				tempRegs = append(tempRegs, objReg)
				_, err := c.compileNode(node.Right, objReg)
				if err != nil {
					return BadRegister, err
				}

				c.emitHasPrivateField(hint, objReg, nameIdx, line)
				return hint, nil
			}
		}

		// Comma discards every operand's value but the last; see
		// compileCommaChain for why a long chain needs iterative folding
		// rather than the two-operand recursive path (issue #242).
		if node.Operator == "," {
			return c.compileCommaChain(node, hint)
		}

		// A long left-associative chain (`a + b + c + ...`) is compiled as an
		// iterative fold instead of recursing once per term, which would keep a
		// register live per level and exhaust the allocator (issue #121).
		if left, ok := node.Left.(*parser.InfixExpression); ok && c.foldableChainLink(left) {
			return c.compileInfixChain(node, hint)
		}

		// Destination-driven operand reads: when an operand is a plain local
		// variable already in a register, feed that register straight to the
		// operator instead of copying it into a fresh temp (eliminates OpMove).
		//
		// Ordering: the left operand is logically evaluated before the right.
		// Reading left directly defers its read to operator-emit time (after the
		// right operand is compiled), so it is only safe when the right operand
		// cannot mutate left — i.e. when right is side-effect-free. The right
		// operand is evaluated last, so reading it directly is always safe.
		var leftReg Register
		if reg, ok := c.simpleLocalRegister(node.Left); ok && isSideEffectFreeOperand(node.Right) {
			leftReg = reg
		} else {
			leftReg = c.regAlloc.Alloc()
			tempRegs = append(tempRegs, leftReg)
			if _, err := c.compileNode(node.Left, leftReg); err != nil {
				return BadRegister, err
			}
		}

		// A right-nested chain (`a + (b + (c + ...))`, however it arose -
		// explicit parens, generated code, reduceRight-style codegen) puts an
		// InfixExpression in the Right slot at every level. Compiling it into
		// a freshly allocated rightReg the ordinary way would hold one
		// register live per nesting level for the whole recursive descent
		// (the temp isn't freed until this call's own emit, which only runs
		// after the entire right subtree - including all its own nested
		// rightRegs - has finished), exhausting the 255-register budget on
		// long chains (issue #239). Threading hint straight down instead
		// lets every level share the same destination register: safe as
		// long as hint doesn't alias leftReg, since compiling the right
		// subtree into hint would otherwise clobber leftReg's value before
		// the operator below reads it. When it does alias, fall back to a
		// real temp exactly as before.
		var rightReg Register
		if reg, ok := c.simpleLocalRegister(node.Right); ok {
			rightReg = reg
		} else if leftReg != hint {
			rightReg = hint
			if _, err := c.compileNode(node.Right, rightReg); err != nil {
				return BadRegister, err
			}
		} else {
			rightReg = c.regAlloc.Alloc()
			tempRegs = append(tempRegs, rightReg)
			if _, err := c.compileNode(node.Right, rightReg); err != nil {
				return BadRegister, err
			}
		}

		if !c.emitStandardBinaryOp(node.Operator, hint, leftReg, rightReg, line) {
			return BadRegister, NewCompileError(node, fmt.Sprintf("unknown standard infix operator '%s'", node.Operator))
		}

		return hint, nil
	}

	// --- Logical Operators (&&, ||, ??) with Short-Circuiting ---

	// As above: fold a run of the same logical operator iteratively rather than
	// recursing once per term (issue #121).
	if left, ok := node.Left.(*parser.InfixExpression); ok && left.Operator == node.Operator {
		return c.compileLogicalChain(node, hint)
	}

	// Manage temporary registers with automatic cleanup
	var tempRegs []Register
	defer func() {
		for _, reg := range tempRegs {
			c.regAlloc.Free(reg)
		}
	}()

	if node.Operator == "||" { // a || b
		// Defer-safety: ensure any placeholder jumps are patched to a valid anchor
		var (
			jumpToRightPlaceholder = -1
			jumpToEndPlaceholder   = -1
			patchedRight           = false
			patchedEnd             = false
		)
		defer func() {
			if jumpToRightPlaceholder >= 0 && !patchedRight {
				c.patchJump(jumpToRightPlaceholder)
				patchedRight = true
			}
			if jumpToEndPlaceholder >= 0 && !patchedEnd {
				c.patchJump(jumpToEndPlaceholder)
				patchedEnd = true
			}
		}()
		leftReg := c.regAlloc.Alloc()
		tempRegs = append(tempRegs, leftReg)
		// Left operand is not in tail position
		oldTailPos := c.inTailPosition
		c.inTailPosition = false
		_, err := c.compileNode(node.Left, leftReg)
		c.inTailPosition = oldTailPos
		if err != nil {
			return BadRegister, err
		}

		// Jump to right eval if left is FALSEY
		jumpToRightPlaceholder = c.emitPlaceholderJump(vm.OpJumpIfFalse, leftReg, line)

		// If left was TRUTHY: result is left, move to hint and jump to end
		c.emitMove(hint, leftReg, line)
		jumpToEndPlaceholder = c.emitPlaceholderJump(vm.OpJump, 0, line)

		// Patch jumpToRightPlaceholder to land here (start of right operand eval)
		c.patchJump(jumpToRightPlaceholder)
		patchedRight = true

		// Compile right operand directly to hint (right may be in tail position)
		_, err = c.compileNode(node.Right, hint)
		if err != nil {
			return BadRegister, err
		}

		// Patch jumpToEndPlaceholder to land here
		c.patchJump(jumpToEndPlaceholder)
		patchedEnd = true
		return hint, nil

	} else if node.Operator == "&&" { // a && b
		// Defer-safety for placeholders in this block
		var (
			jumpToEndPlaceholder         = -1
			jumpSkipFalseMovePlaceholder = -1
			patchedEnd                   = false
			patchedSkip                  = false
		)
		defer func() {
			if jumpToEndPlaceholder >= 0 && !patchedEnd {
				c.patchJump(jumpToEndPlaceholder)
				patchedEnd = true
			}
			if jumpSkipFalseMovePlaceholder >= 0 && !patchedSkip {
				c.patchJump(jumpSkipFalseMovePlaceholder)
				patchedSkip = true
			}
		}()
		leftReg := c.regAlloc.Alloc()
		tempRegs = append(tempRegs, leftReg)
		// Left operand is not in tail position
		oldTailPos := c.inTailPosition
		c.inTailPosition = false
		_, err := c.compileNode(node.Left, leftReg)
		c.inTailPosition = oldTailPos
		if err != nil {
			return BadRegister, err
		}

		// If left is FALSEY, jump to end, result is left
		jumpToEndPlaceholder = c.emitPlaceholderJump(vm.OpJumpIfFalse, leftReg, line)

		// If left was TRUTHY (didn't jump), compile right operand directly to hint (right may be in tail position)
		_, err = c.compileNode(node.Right, hint)
		if err != nil {
			return BadRegister, err
		}
		// Jump over the false path's move
		jumpSkipFalseMovePlaceholder = c.emitPlaceholderJump(vm.OpJump, 0, line)
		// Patch jumpToEndPlaceholder to land here (false path)
		c.patchJump(jumpToEndPlaceholder)
		patchedEnd = true
		// Result is left, move leftReg to hint
		c.emitMove(hint, leftReg, line)

		// Patch the skip jump
		c.patchJump(jumpSkipFalseMovePlaceholder)
		patchedSkip = true

		return hint, nil

	} else if node.Operator == "??" { // a ?? b
		// Defer-safety for placeholders
		var (
			jumpSkipRightPlaceholder = -1
			jumpEndPlaceholder       = -1
			patchedSkip              = false
			patchedEnd               = false
		)
		defer func() {
			if jumpSkipRightPlaceholder >= 0 && !patchedSkip {
				c.patchJump(jumpSkipRightPlaceholder)
				patchedSkip = true
			}
			if jumpEndPlaceholder >= 0 && !patchedEnd {
				c.patchJump(jumpEndPlaceholder)
				patchedEnd = true
			}
		}()
		leftReg := c.regAlloc.Alloc()
		tempRegs = append(tempRegs, leftReg)
		// Left operand is not in tail position
		oldTailPos := c.inTailPosition
		c.inTailPosition = false
		_, err := c.compileNode(node.Left, leftReg)
		c.inTailPosition = oldTailPos
		if err != nil {
			return BadRegister, err
		}

		// Use efficient nullish check opcode
		isNullishReg := c.regAlloc.Alloc()
		tempRegs = append(tempRegs, isNullishReg)
		c.emitIsNullish(isNullishReg, leftReg, line)

		// Jump if *NOT* nullish (jump if false) to skip the right side eval
		jumpSkipRightPlaceholder = c.emitPlaceholderJump(vm.OpJumpIfFalse, isNullishReg, line)

		// --- Eval Right Path ---
		// Compile right operand directly to hint (right may be in tail position)
		_, err = c.compileNode(node.Right, hint)
		if err != nil {
			return BadRegister, err
		}

		// Jump over the skip-right landing pad
		jumpEndPlaceholder = c.emitPlaceholderJump(vm.OpJump, 0, line)

		// --- Skip Right Path ---
		// Land here if left was NOT nullish. Patch the jump from the nullish check.
		c.patchJump(jumpSkipRightPlaceholder)
		patchedSkip = true
		// Result is left (not nullish), move it to hint.
		c.emitMove(hint, leftReg, line)

		// Land here after either path finishes. Patch the jump from the right-eval path.
		c.patchJump(jumpEndPlaceholder)
		patchedEnd = true

		return hint, nil
	}

	return BadRegister, NewCompileError(node, fmt.Sprintf("logical/coalescing operator '%s' compilation fell through", node.Operator))
}

func (c *Compiler) compilePrefixExpression(node *parser.PrefixExpression, hint Register) (Register, errors.PaseratiError) {
	// Manage temporary registers with automatic cleanup
	var tempRegs []Register
	defer func() {
		for _, reg := range tempRegs {
			c.regAlloc.Free(reg)
		}
	}()

	// Special case: delete with unresolvable identifier should return true without throwing
	// This must be checked BEFORE compiling the operand, as unresolvable identifiers would fail
	if node.Operator == "delete" {
		if ident, ok := node.Right.(*parser.Identifier); ok {
			// Strict mode: delete of an unqualified (even parenthesized)
			// identifier is an early SyntaxError (ECMA-262 13.5.1.1).
			if c.chunk.IsStrict {
				c.addError(ident, "SyntaxError: Delete of an unqualified identifier in strict mode.")
				return BadRegister, nil
			}
			// Special case: 'arguments' is a non-configurable binding in function scope
			// Per ECMAScript spec, delete arguments should return false
			if ident.Value == "arguments" {
				c.emitLoadConstant(hint, c.chunk.AddConstant(vm.BooleanValue(false)), node.Token.Line)
				return hint, nil
			}

			// Check if this identifier is resolvable
			_, _, found := c.currentSymbolTable.Resolve(ident.Value)
			if !found {
				// If we're in a with block, the identifier might be a property on the with-object
				// Skip the early return and let the full delete logic handle it
				if c.withBlockDepth > 0 {
					// Fall through to full delete handling below
				} else if c.heapAlloc != nil {
					if _, isGlobal := c.heapAlloc.GetIndex(ident.Value); !isGlobal {
						// Unresolvable reference - return true (per ECMAScript spec)
						c.emitLoadConstant(hint, c.chunk.AddConstant(vm.BooleanValue(true)), node.Token.Line)
						return hint, nil
					}
				} else {
					// No heap allocator - treat as unresolvable, return true
					c.emitLoadConstant(hint, c.chunk.AddConstant(vm.BooleanValue(true)), node.Token.Line)
					return hint, nil
				}
			}
		}
	}

	// For delete operator, skip the general operand compilation since it handles
	// MemberExpression and IndexExpression specially (must NOT call the getter)
	var rightReg Register
	if node.Operator != "delete" {
		// Compile the right operand first (for operators that need the value)
		rightReg = c.regAlloc.Alloc()
		tempRegs = append(tempRegs, rightReg)
		_, err := c.compileNode(node.Right, rightReg)
		if err != nil {
			return BadRegister, err
		}
	}

	// Emit the corresponding unary opcode using hint as destination
	switch node.Operator {
	case "!":
		c.emitNot(hint, rightReg, node.Token.Line)
	case "-":
		c.emitNegate(hint, rightReg, node.Token.Line)
	// --- NEW: Handle Unary Plus (+) ---
	case "+":
		// Unary plus converts operand to number using the dedicated OpToNumber instruction
		c.emitToNumber(hint, rightReg, node.Token.Line)
	// --- NEW: Handle Void ---
	case "void":
		// void operator evaluates operand (for side effects) then returns undefined
		// Operand is already compiled above (rightReg), so we just load undefined
		c.emitLoadUndefined(hint, node.Token.Line)
	// --- NEW ---
	case "~":
		c.emitBitwiseNot(hint, rightReg, node.Token.Line)
	// --- NEW: Handle delete operator ---
	case "delete":
		// delete operator requires special handling based on the operand type
		switch operand := node.Right.(type) {
		case *parser.MemberExpression:
			// Check if this is delete super.property - this must throw ReferenceError
			if _, isSuper := operand.Object.(*parser.SuperExpression); isSuper {
				// delete super.property always throws ReferenceError per ECMAScript spec
				// OpCall reads its argument from errorReg+1: allocate the pair contiguously.
				errorReg := c.regAlloc.AllocContiguous(2)
				msgReg := errorReg + 1
				tempRegs = append(tempRegs, errorReg, msgReg)
				refErrorGlobalIdx := c.GetOrAssignGlobalIndex("ReferenceError")
				c.emitGetGlobal(errorReg, refErrorGlobalIdx, node.Token.Line)

				msgConstIdx := c.chunk.AddConstant(vm.String("Unsupported reference to 'super'"))
				c.emitLoadConstant(msgReg, msgConstIdx, node.Token.Line)

				resultReg := c.regAlloc.Alloc()
				tempRegs = append(tempRegs, resultReg)
				c.emitCall(resultReg, errorReg, 1, node.Token.Line) // Call ReferenceError constructor
				c.emitOpCode(vm.OpThrow, node.Token.Line)
				c.emitByte(byte(resultReg))
				return hint, nil
			}

			// delete obj.prop
			objReg := c.regAlloc.Alloc()
			tempRegs = append(tempRegs, objReg)
			_, err := c.compileNode(operand.Object, objReg)
			if err != nil {
				return BadRegister, err
			}
			// Get property name and add to constant pool
			propName := c.extractPropertyName(operand.Property)
			propIdx := c.chunk.AddConstant(vm.String(propName))
			c.emitDeleteProp(hint, objReg, propIdx, node.Token.Line)

		case *parser.IndexExpression:
			// Check if this is delete super[key] - this must throw ReferenceError
			if _, isSuper := operand.Left.(*parser.SuperExpression); isSuper {
				// delete super[key] always throws ReferenceError per ECMAScript spec
				// OpCall reads its argument from errorReg+1: allocate the pair contiguously.
				errorReg := c.regAlloc.AllocContiguous(2)
				msgReg := errorReg + 1
				tempRegs = append(tempRegs, errorReg, msgReg)
				refErrorGlobalIdx := c.GetOrAssignGlobalIndex("ReferenceError")
				c.emitGetGlobal(errorReg, refErrorGlobalIdx, node.Token.Line)

				msgConstIdx := c.chunk.AddConstant(vm.String("Unsupported reference to 'super'"))
				c.emitLoadConstant(msgReg, msgConstIdx, node.Token.Line)

				resultReg := c.regAlloc.Alloc()
				tempRegs = append(tempRegs, resultReg)
				c.emitCall(resultReg, errorReg, 1, node.Token.Line) // Call ReferenceError constructor
				c.emitOpCode(vm.OpThrow, node.Token.Line)
				c.emitByte(byte(resultReg))
				return hint, nil
			}

			// delete obj[key]
			objReg := c.regAlloc.Alloc()
			tempRegs = append(tempRegs, objReg)
			_, err := c.compileNode(operand.Left, objReg)
			if err != nil {
				return BadRegister, err
			}
			keyReg := c.regAlloc.Alloc()
			tempRegs = append(tempRegs, keyReg)
			_, err = c.compileNode(operand.Index, keyReg)
			if err != nil {
				return BadRegister, err
			}
			c.emitDeleteIndex(hint, objReg, keyReg, node.Token.Line)

		case *parser.Identifier:
			// delete identifier: Check binding type per ECMAScript spec
			// - Local bindings (let/const/var/catch param): return false (not configurable)
			// - Eval-created bindings stored in heap: emit OpDeleteGlobal
			// - Global variables: emit OpDeleteGlobal (checks configurable attribute)
			// - Unresolved identifiers: return true
			// - With block context: delete from with-object if property exists there
			varName := operand.Value

			// Check if we're inside a with block - property might be on the with-object
			if c.withBlockDepth > 0 {
				// Determine fallback behavior based on whether identifier is declared
				// fallback=0: return true (unresolved identifier)
				// fallback=1: return false (declared binding - cannot delete)
				sym, _, found := c.currentSymbolTable.Resolve(varName)

				// For nested functions: local variables should NOT be deleted via with-object.
				// The function's own locals always win over the inherited with-object.
				if found && !sym.IsGlobal && c.currentFuncWithDepth == 0 {
					// Local variable in nested function, no with block in current function
					// Just return false - can't delete local bindings
					c.emitLoadConstant(hint, c.chunk.AddConstant(vm.BooleanValue(false)), node.Token.Line)
					break
				}

				var fallback byte = 0
				if found {
					// Declared binding (local OR global) - cannot delete, fallback to false
					// Per ECMAScript, var declarations at global scope create non-configurable
					// properties on the global object
					fallback = 1
				}
				// Emit runtime check to delete from with-object if property exists
				nameIdx := c.chunk.AddConstant(vm.NewString(varName))
				c.emitDeleteWithProperty(hint, int(nameIdx), fallback, node.Token.Line)
				break // Exit switch to avoid redundant code generation
			}

			// Check if we're in eval mode (compiling direct eval code)
			inEvalMode := c.callerScopeDesc != nil

			// Check if this is a local variable (resolved in symbol table)
			if sym, _, found := c.currentSymbolTable.Resolve(varName); found {
				if inEvalMode {
					// In eval mode, check if variable is from caller scope or created by eval
					// Variables from caller scope are not deletable, but eval-created are
					isFromCaller := false
					if c.callerScopeDesc != nil {
						for _, v := range c.callerScopeDesc.LocalNames {
							if v == varName {
								isFromCaller = true
								break
							}
						}
					}
					if isFromCaller {
						// From caller scope - not deletable
						c.emitLoadConstant(hint, c.chunk.AddConstant(vm.BooleanValue(false)), node.Token.Line)
					} else if sym.IsGlobal {
						// Eval-created binding stored in heap - actually delete it
						c.emitOpCode(vm.OpDeleteGlobal, node.Token.Line)
						c.emitByte(byte(hint))
						c.emitUint16(sym.GlobalIndex)
					} else {
						// Eval-created but stored in register - just return true
						// (Can't actually delete a register at runtime)
						c.emitLoadConstant(hint, c.chunk.AddConstant(vm.BooleanValue(true)), node.Token.Line)
					}
				} else {
					// Not in eval mode - local bindings are never configurable
					// Per ECMAScript spec, delete on non-configurable bindings returns false
					c.emitLoadConstant(hint, c.chunk.AddConstant(vm.BooleanValue(false)), node.Token.Line)
				}
			} else if varName == "arguments" {
				// Special case: 'arguments' is a special non-configurable binding in function scope
				// Per ECMAScript spec, delete arguments returns false
				c.emitLoadConstant(hint, c.chunk.AddConstant(vm.BooleanValue(false)), node.Token.Line)
			} else if c.heapAlloc != nil {
				if heapIdx, isGlobal := c.heapAlloc.GetIndex(varName); isGlobal {
					// It's a global variable - emit OpDeleteGlobal
					c.emitOpCode(vm.OpDeleteGlobal, node.Token.Line)
					c.emitByte(byte(hint))
					c.emitUint16(uint16(heapIdx))
				} else {
					// Not found anywhere - return true (spec behavior for unresolved references)
					c.emitLoadConstant(hint, c.chunk.AddConstant(vm.BooleanValue(true)), node.Token.Line)
				}
			} else {
				// No heap allocator and not local - return true (spec behavior)
				c.emitLoadConstant(hint, c.chunk.AddConstant(vm.BooleanValue(true)), node.Token.Line)
			}

		default:
			// delete <non-reference>: For any other expression (literals, typeof, etc.)
			// Per ECMAScript spec, delete returns true for non-reference expressions
			// We still evaluate the expression for potential side effects
			exprReg := c.regAlloc.Alloc()
			tempRegs = append(tempRegs, exprReg)
			_, err := c.compileNode(node.Right, exprReg)
			if err != nil {
				return BadRegister, err
			}
			// Always return true for non-property-access delete operations
			c.emitLoadConstant(hint, c.chunk.AddConstant(vm.BooleanValue(true)), node.Token.Line)
		}
	// --- END NEW ---
	default:
		return BadRegister, NewCompileError(node, fmt.Sprintf("unknown prefix operator '%s'", node.Operator))
	}

	return hint, nil
}

// mayHaveArguments reports whether `arguments` here can be a function's
// implicit binding, rather than an ordinary (global) name: there is an
// enclosing function that is not an arrow, or the code is a direct eval whose
// caller has the binding, or a class field initializer, where it is an early
// error.
func (c *Compiler) mayHaveArguments() bool {
	for enc := c; enc != nil; enc = enc.enclosing {
		if enc.isClassFieldInitializer || (enc.isFunctionBody && !enc.isArrowFunction) {
			return true
		}
		if d := enc.callerScopeDesc; d != nil {
			return d.HasArgumentsBinding || d.InClassFieldInitializer
		}
	}
	return false
}

// usesCallerArguments reports whether `arguments` here means the implicit
// arguments object of the function that called direct eval: the code is in no
// function of its own but arrows, and nothing declares the name on the way.
func (c *Compiler) usesCallerArguments() bool {
	if _, _, found := c.currentSymbolTable.Resolve("arguments"); found {
		return false
	}
	for enc := c; enc != nil; enc = enc.enclosing {
		if enc.isFunctionBody && !enc.isArrowFunction {
			return false
		}
		if d := enc.callerScopeDesc; d != nil {
			return d.HasArgumentsBinding && !slices.Contains(d.LocalNames, "arguments") && !slices.Contains(d.UpvalueNames, "arguments")
		}
	}
	return false
}

func (c *Compiler) compileTypeofExpression(node *parser.TypeofExpression, hint Register) (Register, errors.PaseratiError) {
	// Special case: typeof with identifier should not throw ReferenceError for undefined variables
	// Per ECMAScript spec, typeof is the only operator with this behavior
	if ident, ok := node.Operand.(*parser.Identifier); ok {
		// Check if identifier exists in symbol table
		// Special handling: 'arguments' is available in function scope but not in symbol table
		_, _, found := c.currentSymbolTable.Resolve(ident.Value)

		// Under skip-typecheck, imported bindings never make it into the compiler's
		// symbol table (the checker normally defines them, and the checker never ran).
		// Without this check, `typeof importedName` would wrongly take the "identifier
		// doesn't exist" path below instead of resolving the real import binding.
		isUnresolvedImport := !found && c.IsModuleMode() && c.moduleBindings != nil &&
			c.moduleBindings.IsImported(ident.Value)

		if !found && !(ident.Value == "arguments" && c.mayHaveArguments()) && !isUnresolvedImport {
			// Identifier doesn't exist (and it's not 'arguments' or an import) - emit
			// special OpTypeofIdentifier that returns "undefined"
			if hint == NoHint || hint == BadRegister {
				hint = c.regAlloc.Alloc()
			}
			if c.withBlockDepth > 0 {
				nameIdx := c.chunk.AddConstant(vm.String(ident.Value))
				c.emitOpCode(vm.OpGetWithPropertyOrUndefined, node.Token.Line)
				c.emitByte(byte(hint))
				c.emitUint16(nameIdx)
				c.emitTypeof(hint, hint, node.Token.Line)
				return hint, nil
			}
			// Under the key the binding actually lives at, when it is one of this
			// module's own not-yet-compiled top-level declarations (#192).
			c.emitTypeofIdentifier(hint, c.unresolvedGlobalKey(ident.Value), node.Token.Line)
			return hint, nil
		}
		// If identifier exists (or is 'arguments'/an import), fall through to normal compilation
	}

	// For all other expressions, compile normally and then typeof
	// Manage temporary registers with automatic cleanup
	var tempRegs []Register
	defer func() {
		for _, reg := range tempRegs {
			c.regAlloc.Free(reg)
		}
	}()

	// Compile the operand being typeof
	exprReg := c.regAlloc.Alloc()
	tempRegs = append(tempRegs, exprReg)
	_, err := c.compileNode(node.Operand, exprReg)
	if err != nil {
		return BadRegister, err
	}

	// Emit the OpTypeof instruction using hint as destination
	c.emitTypeof(hint, exprReg, node.Token.Line)

	return hint, nil
}

// compileTypeAssertionExpression compiles type assertion expressions (value as Type)
// At runtime, type assertions are essentially no-ops since TypeScript type checking
// has already validated them at compile time.
func (c *Compiler) compileTypeAssertionExpression(node *parser.TypeAssertionExpression, hint Register) (Register, errors.PaseratiError) {
	// For type assertions, we simply compile the underlying expression
	// The type checking has already been done by the checker, so at runtime
	// this is just the value itself
	return c.compileNode(node.Expression, hint)
}

// compileSatisfiesExpression compiles satisfies expressions (value satisfies Type)
// At runtime, satisfies expressions are essentially no-ops since TypeScript type checking
// has already validated them at compile time.
func (c *Compiler) compileSatisfiesExpression(node *parser.SatisfiesExpression, hint Register) (Register, errors.PaseratiError) {
	// For satisfies expressions, we simply compile the underlying expression
	// The type checking has already been done by the checker, so at runtime
	// this is just the value itself (preserving the original type)
	return c.compileNode(node.Expression, hint)
}

// compileNonNullExpression compiles non-null assertion expressions (x!)
// At runtime, non-null assertions are no-ops since they only affect the type checker.
func (c *Compiler) compileNonNullExpression(node *parser.NonNullExpression, hint Register) (Register, errors.PaseratiError) {
	// For non-null assertions, we simply compile the underlying expression
	// The type checking has already removed null/undefined from the type
	return c.compileNode(node.Expression, hint)
}

// calculateEffectiveArgCount calculates the effective number of arguments,
// expanding spread elements based on array literal lengths
func (c *Compiler) calculateEffectiveArgCount(arguments []parser.Expression) int {
	count := 0
	for _, arg := range arguments {
		if spreadElement, isSpread := arg.(*parser.SpreadElement); isSpread {
			// For direct array literals, count the elements
			if arrayLit, isArrayLit := spreadElement.Argument.(*parser.ArrayLiteral); isArrayLit {
				count += len(arrayLit.Elements)
			} else {
				// For non-literal arrays, we can't determine the exact count at compile time
				// This case should be handled by the type checker, but add 1 for error recovery
				count += 1
			}
		} else {
			// Regular argument
			count += 1
		}
	}
	return count
}

// hasSpreadArgument checks if any argument is a spread element
func (c *Compiler) hasSpreadArgument(arguments []parser.Expression) bool {
	for _, arg := range arguments {
		if _, isSpread := arg.(*parser.SpreadElement); isSpread {
			return true
		}
	}
	return false
}

// determineTotalArgCount returns the number of argument registers a call
// site needs, expanding spread elements where their length is known at
// compile time (see calculateEffectiveArgCount).
//
// This used to also pad the count up to the callee's declared parameter
// count whenever the checker resolved a static function/signature type
// with trailing optional parameters the call omitted - e.g. `f()` against
// `function f(a?: string) {}` reported 1 argument, not 0, and emitted an
// explicit Undefined into that phantom slot (see the sibling
// compileArgumentsWithOptionalHandling, which had the identical padding
// logic and has been simplified the same way). That padding was entirely
// redundant for its actual purpose (making a default parameter value like
// `function f(a = 5) {}` apply when the argument is omitted): prepareCall
// (pkg/vm/call.go), OpNew's constructor setup, and OpTailCall/
// OpTailCallMethod's frame-reuse path all ALREADY independently fill every
// declared parameter register from the real argument count up to the
// callee's Arity with Undefined, regardless of what count the call site
// passes - which is exactly why default values already worked correctly
// under --no-typecheck, where this padding never ran (no static function
// type to consult there). The padding's only observable effect was
// corrupting `arguments.length` (and the arguments object's own contents)
// with a phantom argument the caller never actually passed. Removing it
// makes a type-checked call site match the untyped one it already agreed
// with for every other case.
func (c *Compiler) determineTotalArgCount(node *parser.CallExpression) int {
	return c.calculateEffectiveArgCount(node.Arguments)
}

func (c *Compiler) compileCallExpression(node *parser.CallExpression, hint Register) (Register, errors.PaseratiError) {
	// Name this call site for "x is not a function" errors (#622). Calls in
	// the arguments are emitted first, so the last call emitted while
	// compiling this expression is its own.
	callStart := len(c.chunk.Code)
	defer func() {
		if c.lastCallEnd > callStart {
			if name := calleeDescription(node.Function); name != "" {
				c.chunk.SetCallSiteName(c.lastCallEnd, name)
			}
		}
	}()
	// Manage temporary registers with automatic cleanup
	var tempRegs []Register
	defer func() {
		for _, reg := range tempRegs {
			c.regAlloc.Free(reg)
		}
	}()

	// Check for nil function (should not happen in valid parser output)
	if node.Function == nil {
		return BadRegister, NewCompileError(node, "compiler internal error: CallExpression.Function is nil")
	}
	// Types are erased around a callee: `o.f!()` and `(o.f as F)()` are method
	// calls, with o as `this`.
	if callee := parser.UnwrapTypeAssertions(node.Function); callee != node.Function {
		erased := *node
		erased.Function = callee
		node = &erased
	}

	// Check if this is a Paserati.reflect<T>() intrinsic call
	if node.ResolvedReflectType != nil {
		return c.compileReflectCall(node, hint)
	}

	// Check if this is a __setPrivateAccessor__, __setPrivateMethod__, or __copyPrivateMethod__ marker call (synthetic call from class compilation)
	if memberExpr, ok := node.Function.(*parser.MemberExpression); ok {
		if propIdent, ok := memberExpr.Property.(*parser.Identifier); ok {
			if propIdent.Value == "__setPrivateAccessor__" {
				return c.compilePrivateAccessorSetup(node, memberExpr.Object, hint, &tempRegs)
			}
			if propIdent.Value == "__setPrivateMethod__" {
				return c.compilePrivateMethodSetup(node, memberExpr.Object, hint, &tempRegs)
			}
			if propIdent.Value == "__copyPrivateMethod__" {
				return c.compilePrivateMethodCopy(node, memberExpr.Object, hint, &tempRegs)
			}
		}
	}

	// Check if this is a super constructor call (super()) - must come before spread check
	if _, isSuperCall := node.Function.(*parser.SuperExpression); isSuperCall {
		return c.compileSuperConstructorCall(node, hint, &tempRegs)
	}

	// Check if this is a direct eval call - needs special opcode for scope access
	// Per ECMAScript, eval(...spread) is STILL a direct eval call - the spread only affects
	// how arguments are evaluated, not the direct/indirect semantics.
	// We need to verify that "eval" refers to the global eval, not a shadowed local variable.
	if node.IsDirectEval {
		// Check if "eval" is shadowed by a local variable
		isGlobalEval := true
		if symbol, _, ok := c.currentSymbolTable.Resolve("eval"); ok && !symbol.IsGlobal {
			// "eval" is a local variable, not the global eval
			isGlobalEval = false
		}
		// Inside a with block (including inherited from enclosing with), "eval" could be shadowed by a property
		// on the with-object. We can't know at compile time, so treat it as a regular call (resolved at runtime)
		if c.withBlockDepth > 0 {
			isGlobalEval = false
		}
		if isGlobalEval {
			// "eval" is the global eval (or not found, which means global)
			return c.compileDirectEval(node, hint, &tempRegs)
		}
		// Fall through to treat as a regular call (indirect eval behavior)
	}

	// Check if any argument uses spread syntax - for non-direct-eval calls
	hasSpread := c.hasSpreadArgument(node.Arguments)
	if hasSpread {
		return c.compileSpreadCallExpression(node, hint, &tempRegs)
	}

	// Check if this is a method call (function is a member expression like obj.method() or obj[key]())
	if memberExpr, isMethodCall := node.Function.(*parser.MemberExpression); isMethodCall {
		// Check if this is a super method call (super.method() or super['method']())
		if _, isSuperMethod := memberExpr.Object.(*parser.SuperExpression); isSuperMethod {
			if err := c.checkSuperPropertyAllowed(memberExpr.Object); err != nil {
				return BadRegister, err
			}
			// Super method call: super.method(args...) or super['method'](args...)
			// This requires special handling:
			// 1. Load 'this' (for the this binding when calling the super method)
			// 2. Use OpGetSuper/OpGetSuperComputed to get the method from the prototype
			// 3. Call the method with 'this' as the this value
			// NOTE: Clear tail position when compiling property expressions and arguments
			oldTailPos := c.inTailPosition
			c.inTailPosition = false

			thisReg := c.regAlloc.Alloc()
			tempRegs = append(tempRegs, thisReg)
			c.emitLoadThis(thisReg, memberExpr.Token.Line)

			// Allocate contiguous block for function + all arguments
			totalArgCount := c.determineTotalArgCount(node)
			blockSize := 1 + totalArgCount
			funcReg := c.regAlloc.AllocContiguous(blockSize)
			for i := 0; i < blockSize; i++ {
				tempRegs = append(tempRegs, funcReg+Register(i))
			}

			// Get the method from super using OpGetSuper or OpGetSuperComputed
			if computedKey, isComputed := memberExpr.Property.(*parser.ComputedPropertyName); isComputed {
				// Computed property: super[expr]()
				propertyReg := c.regAlloc.Alloc()
				tempRegs = append(tempRegs, propertyReg)
				_, err := c.compileNode(computedKey.Expr, propertyReg)
				if err != nil {
					c.inTailPosition = oldTailPos
					return BadRegister, err
				}
				c.chunk.WriteOpCode(vm.OpGetSuperComputed, memberExpr.Token.Line)
				c.chunk.EmitByte(byte(funcReg))
				c.chunk.EmitByte(byte(propertyReg))
			} else {
				// Static property: super.method()
				propertyName := c.extractPropertyName(memberExpr.Property)
				nameConstIdx := c.chunk.AddConstant(vm.String(propertyName))
				c.chunk.WriteOpCode(vm.OpGetSuper, memberExpr.Token.Line)
				c.chunk.EmitByte(byte(funcReg))
				c.chunk.WriteUint16(nameConstIdx)
			}

			// Compile arguments
			_, actualArgCount, err := c.compileArgumentsWithOptionalHandling(node, funcReg+1)
			c.inTailPosition = oldTailPos // Restore after property and arguments
			if err != nil {
				return BadRegister, err
			}

			// Call the super method with 'this' binding (check if in tail position)
			// NOTE: Tail calls are disabled inside try blocks because exception handlers need the frame intact
			if enableTCO && c.inTailPosition && c.tryDepth == 0 {
				c.emitTailCallMethod(hint, funcReg, thisReg, byte(actualArgCount), node.Token.Line)
			} else {
				c.emitCallMethod(hint, funcReg, thisReg, byte(actualArgCount), node.Token.Line)
			}

			return hint, nil
		}

		// Regular method call: obj.method(args...)
	}

	// Check if this is a super index call (super[expr]())
	if indexExpr, isIndexCall := node.Function.(*parser.IndexExpression); isIndexCall {
		if _, isSuperIndex := indexExpr.Left.(*parser.SuperExpression); isSuperIndex {
			if err := c.checkSuperPropertyAllowed(indexExpr.Left); err != nil {
				return BadRegister, err
			}
			// Super index call: super[expr](args...)
			// Similar handling to super.method() but with computed property
			// NOTE: Clear tail position when compiling key expression and arguments
			oldTailPos := c.inTailPosition
			c.inTailPosition = false

			thisReg := c.regAlloc.Alloc()
			tempRegs = append(tempRegs, thisReg)
			c.emitLoadThis(thisReg, indexExpr.Token.Line)

			// Allocate contiguous block for function + all arguments
			totalArgCount := c.determineTotalArgCount(node)
			blockSize := 1 + totalArgCount
			funcReg := c.regAlloc.AllocContiguous(blockSize)
			for i := 0; i < blockSize; i++ {
				tempRegs = append(tempRegs, funcReg+Register(i))
			}

			// Compile the index expression (the key)
			propertyReg := c.regAlloc.Alloc()
			tempRegs = append(tempRegs, propertyReg)
			_, err := c.compileNode(indexExpr.Index, propertyReg)
			if err != nil {
				c.inTailPosition = oldTailPos
				return BadRegister, err
			}

			// Use OpGetSuperComputed to get the method
			c.chunk.WriteOpCode(vm.OpGetSuperComputed, indexExpr.Token.Line)
			c.chunk.EmitByte(byte(funcReg))
			c.chunk.EmitByte(byte(propertyReg))

			// Compile arguments
			_, actualArgCount, err := c.compileArgumentsWithOptionalHandling(node, funcReg+1)
			c.inTailPosition = oldTailPos // Restore after key and arguments
			if err != nil {
				return BadRegister, err
			}

			// Call the super method with 'this' binding
			if enableTCO && c.inTailPosition && c.tryDepth == 0 {
				c.emitTailCallMethod(hint, funcReg, thisReg, byte(actualArgCount), node.Token.Line)
			} else {
				c.emitCallMethod(hint, funcReg, thisReg, byte(actualArgCount), node.Token.Line)
			}

			return hint, nil
		}
	}

	if memberExpr, isMethodCall := node.Function.(*parser.MemberExpression); isMethodCall {
		// Regular method call: obj.method(args...)
		// NOTE: Clear tail position when compiling object, property, and arguments
		oldTailPos := c.inTailPosition
		c.inTailPosition = false

		// 1. Compile the object part (this value)
		thisReg := c.regAlloc.Alloc()
		tempRegs = append(tempRegs, thisReg)
		// fmt.Printf("// [COMPILE DEBUG] Method call: thisReg = R%d\n", thisReg)
		_, err := c.compileNode(memberExpr.Object, thisReg)
		if err != nil {
			c.inTailPosition = oldTailPos
			return BadRegister, err
		}

		// 2. Allocate contiguous block for function + all arguments
		totalArgCount := c.determineTotalArgCount(node)
		blockSize := 1 + totalArgCount // funcReg + arguments
		funcReg := c.regAlloc.AllocContiguous(blockSize)
		// fmt.Printf("// [COMPILE DEBUG] Method call: funcReg = R%d, blockSize = %d, totalArgCount = %d\n", funcReg, blockSize, totalArgCount)
		// Mark the entire block for cleanup
		for i := 0; i < blockSize; i++ {
			tempRegs = append(tempRegs, funcReg+Register(i))
		}

		// 3. Get the method property - handle computed vs regular properties
		if computedKey, isComputed := memberExpr.Property.(*parser.ComputedPropertyName); isComputed {
			// Computed property: obj[expr]()
			propertyReg := c.regAlloc.Alloc()
			tempRegs = append(tempRegs, propertyReg)
			_, err := c.compileNode(computedKey.Expr, propertyReg)
			if err != nil {
				c.inTailPosition = oldTailPos
				return BadRegister, err
			}
			c.emitOpCode(vm.OpGetIndex, memberExpr.Token.Line)
			c.emitByte(byte(funcReg))     // Destination register
			c.emitByte(byte(thisReg))     // Object register
			c.emitByte(byte(propertyReg)) // Key register
		} else {
			// Regular property: obj.prop() or private method: obj.#method()
			propertyName := c.extractPropertyName(memberExpr.Property)
			// Check for private field/method access
			if len(propertyName) > 0 && propertyName[0] == '#' {
				// Private method call: strip # prefix for storage
				fieldName := propertyName[1:]
				// Use branded key to distinguish private fields with same name in different classes
				brandedKey := c.getPrivateFieldKey(fieldName)
				nameConstIdx := c.chunk.AddConstant(vm.String(brandedKey))
				c.emitGetPrivateField(funcReg, thisReg, nameConstIdx, memberExpr.Token.Line)
			} else {
				// Public method call
				nameConstIdx := c.chunk.AddConstant(vm.String(propertyName))
				c.emitGetProp(funcReg, thisReg, nameConstIdx, memberExpr.Token.Line)
			}
		}

		// 4. Compile arguments directly into their target positions (funcReg+1, funcReg+2, ...)
		_, actualArgCount, err := c.compileArgumentsWithOptionalHandling(node, funcReg+1)
		c.inTailPosition = oldTailPos // Restore after object, property, and arguments
		if err != nil {
			return BadRegister, err
		}

		// 5. Emit method call (check if in tail position)
		// NOTE: Tail calls are disabled inside try blocks because exception handlers need the frame intact
		// fmt.Printf("// [COMPILE DEBUG] Method call: emitCallMethod(hint=R%d, funcReg=R%d, thisReg=R%d, argCount=%d)\n", hint, funcReg, thisReg, actualArgCount)
		if enableTCO && c.inTailPosition && c.tryDepth == 0 {
			c.emitTailCallMethod(hint, funcReg, thisReg, byte(actualArgCount), node.Token.Line)
		} else {
			c.emitCallMethod(hint, funcReg, thisReg, byte(actualArgCount), node.Token.Line)
		}

		return hint, nil
	}

	// Check if this is an index expression method call (obj[key]())
	if indexExpr, isIndexCall := node.Function.(*parser.IndexExpression); isIndexCall {
		// Method call: obj[key](args...)
		// NOTE: Clear tail position when compiling object, key, and arguments
		oldTailPos := c.inTailPosition
		c.inTailPosition = false

		// 1. Compile the object part (this value)
		thisReg := c.regAlloc.Alloc()
		tempRegs = append(tempRegs, thisReg)
		_, err := c.compileNode(indexExpr.Left, thisReg)
		if err != nil {
			c.inTailPosition = oldTailPos
			return BadRegister, err
		}

		// 2. Allocate contiguous block for function + all arguments
		totalArgCount := c.determineTotalArgCount(node)
		blockSize := 1 + totalArgCount // funcReg + arguments
		funcReg := c.regAlloc.AllocContiguous(blockSize)
		for i := 0; i < blockSize; i++ {
			tempRegs = append(tempRegs, funcReg+Register(i))
		}

		// 3. Get the method property using index access
		propertyReg := c.regAlloc.Alloc()
		tempRegs = append(tempRegs, propertyReg)
		_, err = c.compileNode(indexExpr.Index, propertyReg)
		if err != nil {
			c.inTailPosition = oldTailPos
			return BadRegister, err
		}
		c.emitOpCode(vm.OpGetIndex, indexExpr.Token.Line)
		c.emitByte(byte(funcReg))     // Destination register
		c.emitByte(byte(thisReg))     // Object register
		c.emitByte(byte(propertyReg)) // Key register

		// 4. Compile arguments
		_, actualArgCount, err := c.compileArgumentsWithOptionalHandling(node, funcReg+1)
		c.inTailPosition = oldTailPos // Restore after object, key, and arguments
		if err != nil {
			return BadRegister, err
		}

		// 5. Emit method call to preserve 'this' binding (check if in tail position)
		// NOTE: Tail calls are disabled inside try blocks because exception handlers need the frame intact
		if enableTCO && c.inTailPosition && c.tryDepth == 0 {
			c.emitTailCallMethod(hint, funcReg, thisReg, byte(actualArgCount), node.Token.Line)
		} else {
			c.emitCallMethod(hint, funcReg, thisReg, byte(actualArgCount), node.Token.Line)
		}

		return hint, nil
	}

	// Check if this is an optional chaining method call (obj?.method(args...))
	if optChain, isOptChain := node.Function.(*parser.OptionalChainingExpression); isOptChain {
		// Optional method call: obj?.method(args...)
		// Need to check if object is nullish, and if not, call method with proper this binding
		oldTailPos := c.inTailPosition
		c.inTailPosition = false

		// 1. Compile the object part (this value)
		thisReg := c.regAlloc.Alloc()
		tempRegs = append(tempRegs, thisReg)
		_, err := c.compileNode(optChain.Object, thisReg)
		if err != nil {
			c.inTailPosition = oldTailPos
			return BadRegister, err
		}

		// 2. Check if the object is null or undefined
		isNullishReg := c.regAlloc.Alloc()
		tempRegs = append(tempRegs, isNullishReg)
		c.emitIsNullish(isNullishReg, thisReg, node.Token.Line)

		// If object is NOT nullish, jump to normal method call
		jumpToCallPos := c.emitPlaceholderJump(vm.OpJumpIfFalse, isNullishReg, node.Token.Line)

		// Object IS nullish - return undefined
		c.emitLoadUndefined(hint, node.Token.Line)
		endJumpPos := c.emitPlaceholderJump(vm.OpJump, 0, node.Token.Line)

		// Object is not null/undefined - do method call
		c.patchJump(jumpToCallPos)

		// 3. Allocate contiguous block for function + all arguments
		totalArgCount := c.determineTotalArgCount(node)
		blockSize := 1 + totalArgCount
		funcReg := c.regAlloc.AllocContiguous(blockSize)
		for i := 0; i < blockSize; i++ {
			tempRegs = append(tempRegs, funcReg+Register(i))
		}

		// 4. Get the method property
		propertyName := c.extractPropertyName(optChain.Property)
		nameConstIdx := c.chunk.AddConstant(vm.String(propertyName))
		c.emitGetProp(funcReg, thisReg, nameConstIdx, node.Token.Line)

		// 5. Compile arguments directly into their target positions
		_, actualArgCount, err := c.compileArgumentsWithOptionalHandling(node, funcReg+1)
		c.inTailPosition = oldTailPos
		if err != nil {
			return BadRegister, err
		}

		// 6. Emit method call with proper this binding
		if enableTCO && c.inTailPosition && c.tryDepth == 0 {
			c.emitTailCallMethod(hint, funcReg, thisReg, byte(actualArgCount), node.Token.Line)
		} else {
			c.emitCallMethod(hint, funcReg, thisReg, byte(actualArgCount), node.Token.Line)
		}

		// 7. Patch the end jump
		c.patchJump(endJumpPos)

		return hint, nil
	}

	// --- Regular function call ---
	// 1. Allocate contiguous block for function + all arguments
	totalArgCount := c.determineTotalArgCount(node)
	blockSize := 1 + totalArgCount // funcReg + arguments

	// Overflow fallback (issue #455 follow-up): a call site's own argument
	// count, on top of whatever registers the enclosing function already
	// has live, can exceed what a single contiguous register run can
	// provide - the register file is hard-capped at 255 addressable slots
	// (Register is a uint8; see regalloc.go's registerLimit). Route such
	// calls through the existing spread-call machinery instead of failing:
	// see compileCallArgOverflow for how and why.
	//
	// This does not apply to a with-context identifier call (checked
	// further below, once the callee has been compiled):
	// OpCallFromWithContext has no spread counterpart, so that combination
	// is left on the original AllocContiguous path, which turns register
	// exhaustion into a normal compile error rather than a crash, same as
	// before this fix.
	_, isIdentCallee := node.Function.(*parser.Identifier)
	inWithContextCall := isIdentCallee && c.currentFuncWithDepth > 0
	funcReg, ok := c.regAlloc.TryAllocContiguous(blockSize)
	if !ok {
		if !inWithContextCall {
			return c.compileCallArgOverflow(node, hint, &tempRegs)
		}
		// with-context edge case: reproduce the pre-existing panic (caught
		// upstream and turned into a normal compile error) by calling the
		// panicking allocator directly.
		funcReg = c.regAlloc.AllocContiguous(blockSize)
	}
	// Mark the entire block for cleanup
	for i := 0; i < blockSize; i++ {
		tempRegs = append(tempRegs, funcReg+Register(i))
	}

	// 2. Compile the expression being called (e.g., function name)
	// NOTE: Clear tail position when compiling the callee AND arguments, as they are NOT in tail position
	// Only the result of THIS call can be in tail position
	oldTailPos := c.inTailPosition
	c.inTailPosition = false
	_, err := c.compileNode(node.Function, funcReg)
	if err != nil {
		c.inTailPosition = oldTailPos
		return BadRegister, err
	}

	// 3. Compile arguments directly into their target positions (funcReg+1, funcReg+2, ...)
	// Arguments are also NOT in tail position - only THIS call's result can be
	_, actualArgCount, err := c.compileArgumentsWithOptionalHandling(node, funcReg+1)
	c.inTailPosition = oldTailPos // Restore after both callee and arguments are compiled
	if err != nil {
		return BadRegister, err
	}

	// Arguments are already in correct positions - no moves needed!

	// 4. Check if this is a generator function call
	// Look at the function's return type to see if it's Generator<...>
	functionType := node.Function.GetComputedType()
	isGeneratorCall := false

	// Debug: Print function type information
	if debugCompiler {
		debugPrintf("// [Generator Detection] Function type: %T\n", functionType)
		if functionType != nil {
			debugPrintf("// [Generator Detection] Function type string: %s\n", functionType.String())
		}
	}

	// NOTE: We do NOT detect generator functions based on return type here.
	// A function that returns a Generator is NOT the same as a generator function.
	// Generator function detection is handled by:
	// 1. Direct calls to function* literals (handled in compileNode for FunctionLiteral)
	// 2. The VM's prepareCall which checks FunctionObject.IsGenerator
	// Detecting based on return type would incorrectly mark regular functions that
	// return generators (e.g., factory functions) as generator functions.
	_ = functionType // Suppress unused variable warning

	// 5. Emit appropriate opcode based on function type
	if isGeneratorCall {
		// Generator function call - create generator object instead of executing
		c.emitOpCode(vm.OpCreateGenerator, node.Token.Line)
		c.emitByte(byte(hint))    // Destination register for generator object
		c.emitByte(byte(funcReg)) // Function register
		// Note: argCount is not used for generator creation, but let's keep it for consistency
		c.emitByte(byte(actualArgCount)) // Argument count
	} else {
		// Check if this is a plain identifier call inside a with block
		// Per ECMAScript 12.3.4.1: When calling a function resolved from a with environment,
		// the thisValue should be the with base object (refEnv.WithBaseObject())
		if ident, isIdent := node.Function.(*parser.Identifier); isIdent && c.currentFuncWithDepth > 0 {
			// Use OpCallFromWithContext to handle proper 'this' binding for with blocks
			// Get local register (255 = no local, use global fallback)
			var localReg Register = 255
			if sym, _, found := c.currentSymbolTable.Resolve(ident.Value); found && !sym.IsGlobal && sym.Register != nilRegister {
				localReg = sym.Register
			}
			nameIdx := c.chunk.AddConstant(vm.NewString(ident.Value))
			c.emitCallFromWithContext(hint, nameIdx, localReg, funcReg, byte(actualArgCount), node.Token.Line)
		} else {
			// Regular function call - check if in tail position
			// NOTE: Tail calls are disabled inside try blocks because exception handlers need the frame intact
			if enableTCO && c.inTailPosition && c.tryDepth == 0 {
				c.emitTailCall(hint, funcReg, byte(actualArgCount), node.Token.Line)
			} else {
				c.emitCall(hint, funcReg, byte(actualArgCount), node.Token.Line)
			}
		}
	}

	return hint, nil
}

// compileTaggedTemplate compiles tag`...` as a call: tag(cookedStrings, ...substitutions)
// The first argument is an array of cooked strings with a .raw property containing raw strings.
// For member expressions (obj.fn`template`), preserves 'this' context.
func (c *Compiler) compileTaggedTemplate(node *parser.TaggedTemplateExpression, hint Register) (Register, errors.PaseratiError) {
	line := node.Token.Line
	// temp regs cleanup
	var tempRegs []Register
	defer func() {
		for _, r := range tempRegs {
			c.regAlloc.Free(r)
		}
	}()

	// Collect cooked strings, raw strings, and substitution expressions
	cookedStrings := []vm.Value{}
	rawStrings := []vm.Value{}
	substitutions := []parser.Expression{}
	for i, part := range node.Template.Parts {
		if i%2 == 0 {
			// Even indices are string parts (TemplateStringPart)
			if tsp, ok := part.(*parser.TemplateStringPart); ok {
				// For invalid escape sequences (ES2018+), cooked value is undefined
				if tsp.CookedIsUndefined {
					cookedStrings = append(cookedStrings, vm.Undefined)
				} else {
					cookedStrings = append(cookedStrings, vm.String(tsp.Value))
				}
				rawStrings = append(rawStrings, vm.String(tsp.Raw))
			} else {
				// Fallback for other node types
				cookedStrings = append(cookedStrings, vm.String(part.String()))
				rawStrings = append(rawStrings, vm.String(part.String()))
			}
		} else if expr, ok := part.(parser.Expression); ok {
			substitutions = append(substitutions, expr)
		}
	}

	// Check if this is a method call (obj.fn`template` or obj[key]`template`)
	// In this case, 'this' must be preserved as the object
	if memberExpr, isMethodCall := node.Tag.(*parser.MemberExpression); isMethodCall {
		// NOTE: Clear tail position while compiling the object/property and the
		// substitutions below - matching every other call-compiling path in
		// this file (see the super-method-call branch above). Without this,
		// c.inTailPosition leaks into a substitution expression that's itself
		// a call (e.g. tag`${makeValue()}` returned directly from a regular
		// function): that inner call then gets compiled as its own tail call,
		// which replaces the current frame and returns straight out of
		// makeValue() - skipping the tag(...) call this whole expression was
		// supposed to make - instead of merely supplying one of its
		// arguments. Found chasing noderati#3 (real ajv's own bundled
		// codegen silently losing scope-captured names): ajv's
		// schemaRefOrVal is exactly `return tag\`${a}${b}${getProperty(c)}\`;`
		// inside a plain function, isolated to this exact shape and filed as
		// paserati#438.
		oldTailPos := c.inTailPosition
		c.inTailPosition = false

		// Method call: obj.fn`template`
		// 1. Compile the object part (this value)
		thisReg := c.regAlloc.Alloc()
		tempRegs = append(tempRegs, thisReg)
		if _, err := c.compileNode(memberExpr.Object, thisReg); err != nil {
			c.inTailPosition = oldTailPos
			return BadRegister, err
		}

		// 2. Allocate contiguous block: function + [cookedStrings, ...subs]
		argCount := 1 + len(substitutions)
		funcBase := c.regAlloc.AllocContiguous(1 + argCount)
		for i := 0; i < 1+argCount; i++ {
			tempRegs = append(tempRegs, funcBase+Register(i))
		}

		// 3. Get the method property
		if computedKey, isComputed := memberExpr.Property.(*parser.ComputedPropertyName); isComputed {
			// Computed property: obj[expr]`template`
			propertyReg := c.regAlloc.Alloc()
			tempRegs = append(tempRegs, propertyReg)
			if _, err := c.compileNode(computedKey.Expr, propertyReg); err != nil {
				return BadRegister, err
			}
			c.emitOpCode(vm.OpGetIndex, memberExpr.Token.Line)
			c.emitByte(byte(funcBase))
			c.emitByte(byte(thisReg))
			c.emitByte(byte(propertyReg))
		} else {
			// Regular property: obj.fn`template`
			propertyName := c.extractPropertyName(memberExpr.Property)
			nameConstIdx := c.chunk.AddConstant(vm.String(propertyName))
			c.emitGetProp(funcBase, thisReg, nameConstIdx, memberExpr.Token.Line)
		}

		// 4. Build cooked strings array and load into funcBase+1
		arrVal := vm.NewArray()
		arr := arrVal.AsArray()
		for _, v := range cookedStrings {
			arr.Append(v)
		}
		rawVal := vm.NewArray()
		rawArr := rawVal.AsArray()
		for _, v := range rawStrings {
			rawArr.Append(v)
		}
		rawArr.SetExtensible(false)
		rawArr.SetFrozen(true)
		// Per ECMAScript spec, template object's raw property: writable=false, enumerable=false, configurable=false
		arr.DefineOwnProperty("raw", rawVal, false, false, false)
		arr.SetExtensible(false)
		arr.SetFrozen(true)
		c.emitLoadNewConstant(funcBase+1, arrVal, line)

		// 5. Compile substitutions into subsequent registers
		for i, expr := range substitutions {
			if _, err := c.compileNode(expr, funcBase+Register(2+i)); err != nil {
				c.inTailPosition = oldTailPos
				return BadRegister, err
			}
		}
		c.inTailPosition = oldTailPos // Restore after object, property, and substitutions

		// 6. Emit method call with 'this' binding (or tail call if in tail position)
		if enableTCO && c.inTailPosition && c.tryDepth == 0 {
			c.emitTailCallMethod(hint, funcBase, thisReg, byte(argCount), line)
		} else {
			c.emitCallMethod(hint, funcBase, thisReg, byte(argCount), line)
		}
		return hint, nil
	}

	// NOTE: Clear tail position while compiling the tag and the substitutions
	// below - see the identical comment in the method-call branch above for
	// why (paserati#438 / noderati#3): without this, a substitution that's
	// itself a call expression (e.g. tag`${makeValue()}` returned directly
	// from a plain function) gets wrongly compiled as its own tail call,
	// which replaces the current frame and returns straight out of
	// makeValue() instead of actually invoking tag(...).
	oldTailPos := c.inTailPosition
	c.inTailPosition = false

	// Non-method call (regular tagged template like tag`template`)
	// Allocate contiguous block: function + [cookedStrings, ...subs]
	argCount := 1 + len(substitutions)
	funcBase := c.regAlloc.AllocContiguous(1 + argCount)
	for i := 0; i < 1+argCount; i++ {
		tempRegs = append(tempRegs, funcBase+Register(i))
	}

	// 1) Compile tag into funcBase
	if _, err := c.compileNode(node.Tag, funcBase); err != nil {
		c.inTailPosition = oldTailPos
		return BadRegister, err
	}

	// 2) Build cooked strings array and load into funcBase+1
	arrVal := vm.NewArray()
	arr := arrVal.AsArray()
	for _, v := range cookedStrings {
		arr.Append(v)
	}
	// Build raw array with unprocessed escape sequences (TRV - Template Raw Value)
	rawVal := vm.NewArray()
	rawArr := rawVal.AsArray()
	for _, v := range rawStrings {
		rawArr.Append(v)
	}
	// Freeze both arrays per ECMAScript spec - template objects are frozen
	rawArr.SetExtensible(false)
	rawArr.SetFrozen(true)
	// Per ECMAScript spec, template object's raw property: writable=false, enumerable=false, configurable=false
	arr.DefineOwnProperty("raw", rawVal, false, false, false)
	arr.SetExtensible(false)
	arr.SetFrozen(true)
	// Load the frozen cooked array (which has .raw property set)
	c.emitLoadNewConstant(funcBase+1, arrVal, line)

	// 3) Compile substitutions into subsequent registers
	for i, expr := range substitutions {
		if _, err := c.compileNode(expr, funcBase+Register(2+i)); err != nil {
			c.inTailPosition = oldTailPos
			return BadRegister, err
		}
	}
	c.inTailPosition = oldTailPos // Restore after tag and substitutions

	// 4) Emit call: tag(cookedStrings, ...subs) (or tail call if in tail position)
	// IMPORTANT: Do not reuse funcBase as the destination; use 'hint' only, leaving funcBase intact until after emit
	if enableTCO && c.inTailPosition && c.tryDepth == 0 {
		c.emitTailCall(hint, funcBase, byte(argCount), line)
	} else {
		c.emitCall(hint, funcBase, byte(argCount), line)
	}
	// Ensure funcBase block stays alive through the call; cleanup is handled by tempRegs defer
	return hint, nil
}

// compileSpreadCallExpression handles function calls that contain spread syntax
func (c *Compiler) compileSpreadCallExpression(node *parser.CallExpression, hint Register, tempRegs *[]Register) (Register, errors.PaseratiError) {
	// There is no spread tail call, and nothing inside a spread call (callee,
	// receiver, arguments) is in tail position: without this, the single
	// spread method path compiled `return o.m(...mk())`'s inner mk() as an
	// OpTailCall, which returned mk's array from the enclosing function.
	oldTailPos := c.inTailPosition
	c.inTailPosition = false
	defer func() { c.inTailPosition = oldTailPos }()
	// Check if this is the simple case: single spread argument with no regular args
	isSingleSpread := len(node.Arguments) == 1
	if isSingleSpread {
		if spreadElement, isSpread := node.Arguments[0].(*parser.SpreadElement); isSpread {
			// Fast path for single spread: func(...arr)
			return c.compileSingleSpreadCall(node, spreadElement, hint, tempRegs)
		}
	}

	// Complex case: multiple spreads or mixed regular/spread arguments
	// Strategy: build an array at runtime containing all arguments, then use OpSpreadCall
	return c.compileMultiSpreadCall(node, hint, tempRegs)
}

// compileSingleSpreadCall handles the simple case: func(...arr) with a single spread
func (c *Compiler) compileSingleSpreadCall(node *parser.CallExpression, spreadElement *parser.SpreadElement, hint Register, tempRegs *[]Register) (Register, errors.PaseratiError) {

	// Check if this is a method call
	if memberExpr, isMethodCall := node.Function.(*parser.MemberExpression); isMethodCall {
		// Method call with spread: obj.method(...args)

		// Check if this is a super method call (super.method(...args))
		if _, isSuperMethod := memberExpr.Object.(*parser.SuperExpression); isSuperMethod {
			// 1. Load 'this' (for the this binding when calling the super method)
			thisReg := c.regAlloc.Alloc()
			*tempRegs = append(*tempRegs, thisReg)
			c.emitLoadThis(thisReg, memberExpr.Token.Line)

			// 2. Get the method from super using OpGetSuper/OpGetSuperComputed
			funcReg := c.regAlloc.Alloc()
			*tempRegs = append(*tempRegs, funcReg)
			if computedKey, isComputed := memberExpr.Property.(*parser.ComputedPropertyName); isComputed {
				propertyReg := c.regAlloc.Alloc()
				*tempRegs = append(*tempRegs, propertyReg)
				_, err := c.compileNode(computedKey.Expr, propertyReg)
				if err != nil {
					return BadRegister, err
				}
				c.chunk.WriteOpCode(vm.OpGetSuperComputed, memberExpr.Token.Line)
				c.chunk.EmitByte(byte(funcReg))
				c.chunk.EmitByte(byte(propertyReg))
			} else {
				propertyName := c.extractPropertyName(memberExpr.Property)
				nameConstIdx := c.chunk.AddConstant(vm.String(propertyName))
				c.chunk.WriteOpCode(vm.OpGetSuper, memberExpr.Token.Line)
				c.chunk.EmitByte(byte(funcReg))
				c.chunk.WriteUint16(nameConstIdx)
			}

			// 3. Compile the spread argument (array to spread)
			spreadArgReg := c.regAlloc.Alloc()
			*tempRegs = append(*tempRegs, spreadArgReg)
			_, err := c.compileNode(spreadElement.Argument, spreadArgReg)
			if err != nil {
				return BadRegister, err
			}

			// 4. Emit OpSpreadCallMethod with the real 'this' binding
			c.emitSpreadCallMethod(hint, funcReg, thisReg, spreadArgReg, node.Token.Line)

			return hint, nil
		}

		// 1. Compile the object part (this value)
		thisReg := c.regAlloc.Alloc()
		*tempRegs = append(*tempRegs, thisReg)
		_, err := c.compileNode(memberExpr.Object, thisReg)
		if err != nil {
			return BadRegister, err
		}

		// 2. Compile the method function
		funcReg := c.regAlloc.Alloc()
		*tempRegs = append(*tempRegs, funcReg)
		propertyName := c.extractPropertyName(memberExpr.Property)
		nameConstIdx := c.chunk.AddConstant(vm.String(propertyName))
		c.emitGetProp(funcReg, thisReg, nameConstIdx, memberExpr.Token.Line)

		// 3. Compile the spread argument (array to spread)
		spreadArgReg := c.regAlloc.Alloc()
		*tempRegs = append(*tempRegs, spreadArgReg)
		_, err = c.compileNode(spreadElement.Argument, spreadArgReg)
		if err != nil {
			return BadRegister, err
		}

		// 4. Emit OpSpreadCallMethod
		c.emitSpreadCallMethod(hint, funcReg, thisReg, spreadArgReg, node.Token.Line)

		return hint, nil
	} else if indexExpr, isIndexCall := node.Function.(*parser.IndexExpression); isIndexCall {
		// Computed method call with spread: obj[key](...args) or super[key](...args)

		var thisReg Register
		funcReg := c.regAlloc.Alloc()
		*tempRegs = append(*tempRegs, funcReg)

		if _, isSuperIndex := indexExpr.Left.(*parser.SuperExpression); isSuperIndex {
			// super[key](...args): 'this' is the actual instance, method comes from super
			thisReg = c.regAlloc.Alloc()
			*tempRegs = append(*tempRegs, thisReg)
			c.emitLoadThis(thisReg, indexExpr.Token.Line)

			propertyReg := c.regAlloc.Alloc()
			*tempRegs = append(*tempRegs, propertyReg)
			_, err := c.compileNode(indexExpr.Index, propertyReg)
			if err != nil {
				return BadRegister, err
			}
			c.chunk.WriteOpCode(vm.OpGetSuperComputed, indexExpr.Token.Line)
			c.chunk.EmitByte(byte(funcReg))
			c.chunk.EmitByte(byte(propertyReg))
		} else {
			// Preserve 'this' binding: obj[key](...args)
			thisReg = c.regAlloc.Alloc()
			*tempRegs = append(*tempRegs, thisReg)
			_, err := c.compileNode(indexExpr.Left, thisReg)
			if err != nil {
				return BadRegister, err
			}

			propertyReg := c.regAlloc.Alloc()
			*tempRegs = append(*tempRegs, propertyReg)
			_, err = c.compileNode(indexExpr.Index, propertyReg)
			if err != nil {
				return BadRegister, err
			}
			c.chunk.WriteOpCode(vm.OpGetIndex, indexExpr.Token.Line)
			c.chunk.EmitByte(byte(funcReg))
			c.chunk.EmitByte(byte(thisReg))
			c.chunk.EmitByte(byte(propertyReg))
		}

		// Compile the spread argument (array to spread)
		spreadArgReg := c.regAlloc.Alloc()
		*tempRegs = append(*tempRegs, spreadArgReg)
		_, err := c.compileNode(spreadElement.Argument, spreadArgReg)
		if err != nil {
			return BadRegister, err
		}

		c.emitSpreadCallMethod(hint, funcReg, thisReg, spreadArgReg, node.Token.Line)

		return hint, nil
	} else {
		// Regular function call with spread: func(...args)

		// 1. Compile the function
		// NOTE: Clear tail position when compiling the callee AND arguments
		oldTailPos := c.inTailPosition
		c.inTailPosition = false
		funcReg := c.regAlloc.Alloc()
		*tempRegs = append(*tempRegs, funcReg)
		_, err := c.compileNode(node.Function, funcReg)
		if err != nil {
			c.inTailPosition = oldTailPos
			return BadRegister, err
		}

		// 2. Compile the spread argument (array to spread)
		// Arguments are also NOT in tail position
		spreadArgReg := c.regAlloc.Alloc()
		*tempRegs = append(*tempRegs, spreadArgReg)
		_, err = c.compileNode(spreadElement.Argument, spreadArgReg)
		c.inTailPosition = oldTailPos // Restore after function and arguments
		if err != nil {
			return BadRegister, err
		}

		// 3. Emit OpSpreadCall
		c.emitSpreadCall(hint, funcReg, spreadArgReg, node.Token.Line)

		return hint, nil
	}
}

// compileMultiSpreadCall handles multiple spreads or mixed regular/spread arguments
// Example: func(1, 2, ...arr1, ...arr2, 5)
// Strategy: Build an array at runtime: [1, 2, ...arr1, ...arr2, 5], then use OpSpreadCall
func (c *Compiler) compileMultiSpreadCall(node *parser.CallExpression, hint Register, tempRegs *[]Register) (Register, errors.PaseratiError) {
	line := node.Token.Line

	// 1. Compile the function
	oldTailPos := c.inTailPosition
	c.inTailPosition = false
	funcReg := c.regAlloc.Alloc()
	*tempRegs = append(*tempRegs, funcReg)

	// Check if this is a method call
	var thisReg Register = BadRegister
	if memberExpr, isMethodCall := node.Function.(*parser.MemberExpression); isMethodCall {
		// Check if this is a super method call (super.method(args...))
		if _, isSuperMethod := memberExpr.Object.(*parser.SuperExpression); isSuperMethod {
			// Load 'this' (for the this binding when calling the super method)
			thisReg = c.regAlloc.Alloc()
			*tempRegs = append(*tempRegs, thisReg)
			c.emitLoadThis(thisReg, memberExpr.Token.Line)

			// Get the method from super using OpGetSuper/OpGetSuperComputed
			if computedKey, isComputed := memberExpr.Property.(*parser.ComputedPropertyName); isComputed {
				propertyReg := c.regAlloc.Alloc()
				*tempRegs = append(*tempRegs, propertyReg)
				_, err := c.compileNode(computedKey.Expr, propertyReg)
				if err != nil {
					c.inTailPosition = oldTailPos
					return BadRegister, err
				}
				c.chunk.WriteOpCode(vm.OpGetSuperComputed, memberExpr.Token.Line)
				c.chunk.EmitByte(byte(funcReg))
				c.chunk.EmitByte(byte(propertyReg))
			} else {
				propertyName := c.extractPropertyName(memberExpr.Property)
				nameConstIdx := c.chunk.AddConstant(vm.String(propertyName))
				c.chunk.WriteOpCode(vm.OpGetSuper, memberExpr.Token.Line)
				c.chunk.EmitByte(byte(funcReg))
				c.chunk.WriteUint16(nameConstIdx)
			}
		} else {
			// Method call: obj.method(args)
			// Compile the object (this value)
			thisReg = c.regAlloc.Alloc()
			*tempRegs = append(*tempRegs, thisReg)
			_, err := c.compileNode(memberExpr.Object, thisReg)
			if err != nil {
				return BadRegister, err
			}

			// Compile the method function
			propertyName := c.extractPropertyName(memberExpr.Property)
			nameConstIdx := c.chunk.AddConstant(vm.String(propertyName))
			c.emitGetProp(funcReg, thisReg, nameConstIdx, line)
		}
	} else if indexExpr, isIndexCall := node.Function.(*parser.IndexExpression); isIndexCall {
		// Computed method call: obj[key](args) or super[key](args)
		if _, isSuperIndex := indexExpr.Left.(*parser.SuperExpression); isSuperIndex {
			thisReg = c.regAlloc.Alloc()
			*tempRegs = append(*tempRegs, thisReg)
			c.emitLoadThis(thisReg, indexExpr.Token.Line)

			propertyReg := c.regAlloc.Alloc()
			*tempRegs = append(*tempRegs, propertyReg)
			_, err := c.compileNode(indexExpr.Index, propertyReg)
			if err != nil {
				c.inTailPosition = oldTailPos
				return BadRegister, err
			}
			c.chunk.WriteOpCode(vm.OpGetSuperComputed, indexExpr.Token.Line)
			c.chunk.EmitByte(byte(funcReg))
			c.chunk.EmitByte(byte(propertyReg))
		} else {
			thisReg = c.regAlloc.Alloc()
			*tempRegs = append(*tempRegs, thisReg)
			_, err := c.compileNode(indexExpr.Left, thisReg)
			if err != nil {
				c.inTailPosition = oldTailPos
				return BadRegister, err
			}

			propertyReg := c.regAlloc.Alloc()
			*tempRegs = append(*tempRegs, propertyReg)
			_, err = c.compileNode(indexExpr.Index, propertyReg)
			if err != nil {
				c.inTailPosition = oldTailPos
				return BadRegister, err
			}
			c.chunk.WriteOpCode(vm.OpGetIndex, indexExpr.Token.Line)
			c.chunk.EmitByte(byte(funcReg))
			c.chunk.EmitByte(byte(thisReg))
			c.chunk.EmitByte(byte(propertyReg))
		}
	} else {
		// Regular function call
		_, err := c.compileNode(node.Function, funcReg)
		if err != nil {
			c.inTailPosition = oldTailPos
			return BadRegister, err
		}
	}

	// 2. Build an array containing all arguments (regular and spread)
	// We'll use array literal syntax with spread elements
	// Arguments are NOT in tail position - keep inTailPosition = false
	arrayReg := c.regAlloc.Alloc()
	*tempRegs = append(*tempRegs, arrayReg)

	// Create an array literal node to compile
	arrayLiteral := &parser.ArrayLiteral{
		Elements: node.Arguments, // Already contains spread elements
		Token:    node.Token,
	}

	_, err := c.compileArrayLiteral(arrayLiteral, arrayReg)
	c.inTailPosition = oldTailPos // Restore after function and arguments are compiled
	if err != nil {
		return BadRegister, err
	}

	// 3. Emit the appropriate spread call opcode
	if thisReg != BadRegister {
		// Method call with spread
		c.emitSpreadCallMethod(hint, funcReg, thisReg, arrayReg, line)
	} else {
		// Regular function call with spread
		c.emitSpreadCall(hint, funcReg, arrayReg, line)
	}

	return hint, nil
}

// compileCallArgOverflow compiles a plain (non-spread) function call whose
// "funcReg + arguments" block is too large for a single contiguous register
// run to hold (issue #455 follow-up). The register file is hard-capped at
// 255 addressable slots (Register is a uint8; see regalloc.go's
// registerLimit), so once a call site's argument count - on top of whatever
// registers the enclosing function already has live - approaches that
// budget, AllocContiguous can no longer find room for the block, even
// though before this fix that was fatal to compiling the call at all.
//
// The fix reuses two pieces of machinery that already exist for exactly
// this kind of overflow:
//   - compileArrayLiteral's "large literal" path (compile_literal.go)
//     builds an array without ever needing all N element registers live at
//     once: it pre-allocates the array on the heap via OpAllocArray and
//     fills it in small contiguous chunks (falling back to one-by-one via
//     OpArrayCopy when even a chunk can't get contiguous registers).
//   - OpSpreadCall's VM handler (extractSpreadArguments) turns that heap
//     array into a plain Go slice with no register-count limit at all;
//     prepareCall then copies it into the callee's new frame the same way
//     it would any other argument slice.
//
// Together these move the argument list off the register file entirely for
// the call, so no new opcode is needed - this is the same strategy
// compileMultiSpreadCall already uses for calls with `...spread` arguments,
// applied here to a plain, spread-free argument list instead.
//
// Two behaviors the normal OpCall path supports are intentionally not
// emulated here:
//   - Tail-call optimization: there is no OpSpreadTailCall, so a call that
//     would otherwise be compiled as a tail call is emitted as a plain
//     (non-tail) OpSpreadCall instead. This only affects calls that could
//     not compile at all before this change, so it's a strict improvement,
//     not a regression.
//   - with-context identifier calls (OpCallFromWithContext): the caller
//     (compileCallExpression) does not route those here, leaving them on
//     the original AllocContiguous path and its pre-existing
//     register-exhaustion-becomes-a-compile-error behavior, rather than
//     silently changing 'this' resolution semantics inside a with block.
func (c *Compiler) compileCallArgOverflow(node *parser.CallExpression, hint Register, tempRegs *[]Register) (Register, errors.PaseratiError) {
	line := node.Token.Line

	// NOTE: Clear tail position when compiling the callee AND arguments,
	// as they are NOT in tail position - only the result of THIS call can
	// be (see the identical comment on the normal path above).
	oldTailPos := c.inTailPosition
	c.inTailPosition = false

	funcReg := c.regAlloc.Alloc()
	*tempRegs = append(*tempRegs, funcReg)
	if _, err := c.compileNode(node.Function, funcReg); err != nil {
		c.inTailPosition = oldTailPos
		return BadRegister, err
	}

	// Build an array containing all (spread-free - hasSpreadArgument was
	// already checked before compileCallExpression ever reaches this point)
	// arguments, using the same chunked machinery a large array literal
	// uses.
	arrayReg := c.regAlloc.Alloc()
	*tempRegs = append(*tempRegs, arrayReg)
	arrayLiteral := &parser.ArrayLiteral{
		Elements: node.Arguments,
		Token:    node.Token,
	}
	_, err := c.compileArrayLiteral(arrayLiteral, arrayReg)
	c.inTailPosition = oldTailPos // Restore after callee and arguments are compiled
	if err != nil {
		return BadRegister, err
	}

	c.emitSpreadCall(hint, funcReg, arrayReg, line)
	return hint, nil
}

func (c *Compiler) compileIfExpression(node *parser.IfExpression, hint Register) (Register, errors.PaseratiError) {
	// local helpers for safe slicing in debug prints
	min := func(a, b int) int {
		if a < b {
			return a
		}
		return b
	}
	max := func(a, b int) int {
		if a > b {
			return a
		}
		return b
	}

	// Defer-safety: ensure jump placeholders always get patched to a valid anchor
	// even if later logic returns early. We track anchors and whether we patched.
	var (
		jumpIfFalsePos  = -1
		jumpElsePos     = -1
		patchedIfFalse  = false
		patchedElseJump = false
		hasElse         = false
		elseAnchor      = -1 // start of else block
		noElseEndAnchor = -1 // end of if block when there is no else
	)
	defer func() {
		if jumpIfFalsePos >= 0 && !patchedIfFalse {
			// Decide anchor: prefer elseAnchor if we recorded it; otherwise use noElseEndAnchor; as a last resort, current code length
			anchor := elseAnchor
			if anchor < 0 {
				anchor = noElseEndAnchor
			}
			if anchor < 0 {
				anchor = len(c.chunk.Code)
			}
			// Compute and write offset
			c.patchJumpToTarget(jumpIfFalsePos, anchor)
			patchedIfFalse = true
			debugPrintf("[IfExpr][defer] Patched OpJumpIfFalse at pos=%d to anchor=%d", jumpIfFalsePos, anchor)
		}
		if hasElse && jumpElsePos >= 0 && !patchedElseJump {
			// Patch else-jump to end of else (current end)
			c.patchJump(jumpElsePos)
			patchedElseJump = true
			debugPrintf("[IfExpr][defer] Patched OpJump (over else) at pos=%d to end", jumpElsePos)
		}
	}()
	// conditionReg is freed immediately after its one use (the conditional
	// jump below), not deferred to this function's own return, so a deeply
	// nested if-statement doesn't hold it live for the entire nested chain
	// underneath it - see paserati#426, where 150+ nested ifs exhausted the
	// 255-register budget this way even though conditionReg is dead well
	// before the function returns. condFreed guards the fallback defer (for
	// the early-return error path below, before the jump is even emitted)
	// against double-freeing a register that was already freed and possibly
	// reallocated to something else.
	conditionReg := c.regAlloc.Alloc()
	condFreed := false
	defer func() {
		if !condFreed {
			c.regAlloc.Free(conditionReg)
		}
	}()

	// 1. Compile the condition
	_, err := c.compileNode(node.Condition, conditionReg)
	if err != nil {
		return BadRegister, err
	}

	// Per ECMAScript spec, if statement completion value should be undefined when:
	// - condition is false and there's no else clause
	// - a branch is taken but doesn't produce a value (empty body)
	// Pre-initialize hint to undefined BEFORE the jump so both branches see it.
	// This ensures that when condition is false (no else), we return undefined, not the previous value.
	if hint != BadRegister {
		c.emitLoadUndefined(hint, node.Token.Line)
	}

	// 2. Emit placeholder jump for false condition
	debugPrintf("[IfExpr] Before OpJumpIfFalse emit: codeLen=%d", len(c.chunk.Code))
	jumpIfFalsePos = c.emitPlaceholderJump(vm.OpJumpIfFalse, conditionReg, node.Token.Line)
	debugPrintf("[IfExpr] Emitted OpJumpIfFalse at pos=%d; codeLen now=%d", jumpIfFalsePos, len(c.chunk.Code))
	// conditionReg's only use was as the jump's operand above - free it now
	// rather than holding it live through the (possibly deeply nested)
	// consequence/alternative below.
	c.regAlloc.Free(conditionReg)
	condFreed = true

	// 3. Compile the consequence block directly into hint, rather than into a
	// separate scratch register that gets copied to hint afterward. hint was
	// already pre-initialized to undefined above (or is BadRegister, meaning
	// the caller has no use for a completion value at all - the
	// overwhelmingly common case for an if-statement not in tail/completion
	// position), so if the consequence itself produces no completion value,
	// hint correctly keeps holding that default - exactly the same contract
	// the old "compile into a scratch register, then conditionally copy to
	// hint" two-step provided, just without the scratch register. That
	// register had to stay live for the *entire* nested compilation (a
	// further-nested if writes into it in turn), so a chain of N nested
	// if-statements previously pinned N live registers simultaneously for a
	// value that was always going to end up equal to hint anyway. See
	// paserati#426 (150+ nested ifs exhausting the 255-register budget at
	// ~1-2 registers held per nesting level for no reason).
	_, err = c.compileNode(node.Consequence, hint)
	if err != nil {
		return BadRegister, err
	}
	// Dump disassembly after consequence compilation, before any patching
	if debugCompiler {
		debugPrintf("[IfExpr] Disassembly after consequence, pre-patch (codeLen=%d):\n%s", len(c.chunk.Code), c.chunk.DisassembleChunk("<if-consequence>"))
	}
	// TODO: How does an if-expr produce a value? Need convention.
	// Does the last expr statement value remain in a register?

	if node.Alternative != nil {
		hasElse = true
		// 4a. If there's an else, emit placeholder jump over the else block
		debugPrintf("[IfExpr] Else present. Before OpJump emit-over-else: codeLen=%d", len(c.chunk.Code))
		jumpElsePos = c.emitPlaceholderJump(vm.OpJump, 0, node.Consequence.Token.Line)
		debugPrintf("[IfExpr] Emitted OpJump over else at pos=%d; codeLen now=%d", jumpElsePos, len(c.chunk.Code))

		// 5a. Backpatch the OpJumpIfFalse to jump *here* (start of else)
		elseAnchor = len(c.chunk.Code)
		debugPrintf("[IfExpr] Patching OpJumpIfFalse at pos=%d to elseAnchor=%d; codeLen=%d", jumpIfFalsePos, elseAnchor, len(c.chunk.Code))
		c.patchJump(jumpIfFalsePos)
		patchedIfFalse = true
		debugPrintf("[IfExpr] Patched OpJumpIfFalse at pos=%d; codeLen=%d; bytes=%v", jumpIfFalsePos, len(c.chunk.Code), c.chunk.Code[max(0, jumpIfFalsePos-4):min(len(c.chunk.Code), jumpIfFalsePos+6)])
		if debugCompiler {
			debugPrintf("[IfExpr] Disassembly after patchJumpIfFalse (else path entry):\n%s", c.chunk.DisassembleChunk("<if-else-entry>"))
		}

		// 6a. Compile the alternative block directly into hint - same
		// rationale as the consequence above (paserati#426).
		_, err := c.compileNode(node.Alternative, hint)
		if err != nil {
			return BadRegister, err
		}

		// 7a. Backpatch the OpJump to jump *here* (end of else block)
		debugPrintf("[IfExpr] Patching OpJump over else at pos=%d; codeLen=%d", jumpElsePos, len(c.chunk.Code))
		c.patchJump(jumpElsePos)
		patchedElseJump = true
		debugPrintf("[IfExpr] Patched OpJump over else at pos=%d; codeLen=%d; bytes=%v", jumpElsePos, len(c.chunk.Code), c.chunk.Code[max(0, jumpElsePos-4):min(len(c.chunk.Code), jumpElsePos+6)])
		if debugCompiler {
			debugPrintf("[IfExpr] Disassembly after patchJump over else (end):\n%s", c.chunk.DisassembleChunk("<if-else-exit>"))
		}

	} else {
		// 4b. If no else, backpatch OpJumpIfFalse to jump *here* (end of if block)
		noElseEndAnchor = len(c.chunk.Code)
		debugPrintf("[IfExpr] No else. Patching OpJumpIfFalse at pos=%d to endAnchor=%d; codeLen=%d", jumpIfFalsePos, noElseEndAnchor, len(c.chunk.Code))
		c.patchJump(jumpIfFalsePos)
		patchedIfFalse = true
		debugPrintf("[IfExpr] Patched (no-else) OpJumpIfFalse at pos=%d; codeLen=%d; bytes=%v", jumpIfFalsePos, len(c.chunk.Code), c.chunk.Code[max(0, jumpIfFalsePos-4):min(len(c.chunk.Code), jumpIfFalsePos+6)])
		if debugCompiler {
			debugPrintf("[IfExpr] Disassembly after patchJumpIfFalse (no-else end):\n%s", c.chunk.DisassembleChunk("<if-no-else-exit>"))
		}
	}

	// Return hint if we have a completion value register
	if hint != BadRegister {
		return hint, nil
	}
	return BadRegister, nil
}

// determineTotalArgCountForNew is the `new` expression counterpart of
// determineTotalArgCount - see that function's comment for why it no
// longer pads the count up to the constructor's declared parameter count
// for omitted trailing optional parameters. OpNew's own constructor-frame
// setup (pkg/vm/vm.go, the "Copy fixed arguments (up to Arity)" loop)
// already independently fills every declared parameter register up to
// Arity with Undefined regardless of the real argument count, so the
// padding here was equally redundant and had the same
// arguments.length-corrupting effect.
func (c *Compiler) determineTotalArgCountForNew(node *parser.NewExpression) int {
	return c.calculateEffectiveArgCount(node.Arguments)
}

// compileArgumentsWithOptionalHandlingForNew compiles `new` expression
// arguments - see determineTotalArgCountForNew for why it no longer pads
// the count for omitted trailing optional constructor parameters.
func (c *Compiler) compileArgumentsWithOptionalHandlingForNew(node *parser.NewExpression, firstArgReg Register) ([]Register, int, errors.PaseratiError) {
	providedArgCount := len(node.Arguments)
	finalArgCount := providedArgCount

	// Ensure argument registers exist (same fix as compileArgumentsWithOptionalHandling)
	if finalArgCount > 0 {
		// Ensure all argument registers are allocated
		if firstArgReg == c.regAlloc.nextReg {
			c.regAlloc.AllocContiguous(finalArgCount)
		} else {
			// Use int arithmetic to avoid uint8 overflow issues
			lastArgRegInt := int(firstArgReg) + finalArgCount - 1
			if lastArgRegInt >= int(c.regAlloc.nextReg) {
				needed := lastArgRegInt - int(c.regAlloc.nextReg) + 1
				if needed > 0 {
					c.regAlloc.AllocContiguous(needed)
				}
			}
		}
	}

	// Create slice of target registers
	argRegs := make([]Register, finalArgCount)
	for i := 0; i < finalArgCount; i++ {
		argRegs[i] = firstArgReg + Register(i)
	}

	// Compile provided arguments
	for i, arg := range node.Arguments {
		if i < len(argRegs) {
			_, err := c.compileNode(arg, argRegs[i])
			if err != nil {
				return nil, 0, err
			}
		}
	}

	return argRegs, finalArgCount, nil
}

// compilePrivateAccessorSetup compiles a synthetic __setPrivateAccessor__ call
// This is generated by class compilation to set up private getters/setters
// Arguments: [name: string, getter: function|undefined, setter: function|undefined]
func (c *Compiler) compilePrivateAccessorSetup(node *parser.CallExpression, objExpr parser.Expression, hint Register, tempRegs *[]Register) (Register, errors.PaseratiError) {
	line := node.Token.Line
	debugPrintf("// DEBUG compilePrivateAccessorSetup: called\n")

	// Verify we have exactly 3 arguments
	if len(node.Arguments) != 3 {
		return BadRegister, NewCompileError(node, "__setPrivateAccessor__ requires exactly 3 arguments")
	}

	// Compile the object (should be 'this')
	objReg := c.regAlloc.Alloc()
	*tempRegs = append(*tempRegs, objReg)
	_, err := c.compileNode(objExpr, objReg)
	if err != nil {
		return BadRegister, err
	}

	// Get the field name first (should be a string literal) so we can use it as name hint
	nameArg, ok := node.Arguments[0].(*parser.StringLiteral)
	if !ok {
		return BadRegister, NewCompileError(node.Arguments[0], "__setPrivateAccessor__ name must be a string literal")
	}

	// Compile getter function with correct name hint ("get #fieldName")
	getterReg := c.regAlloc.Alloc()
	*tempRegs = append(*tempRegs, getterReg)
	if funcLit, isFuncLit := node.Arguments[1].(*parser.FunctionLiteral); isFuncLit {
		funcConstIndex, freeSymbols, compileErr := c.compileFunctionLiteralStrict(funcLit, "get #"+nameArg.Value)
		if compileErr != nil {
			return BadRegister, compileErr
		}
		c.emitClosure(getterReg, funcConstIndex, funcLit, freeSymbols)
	} else {
		_, err = c.compileNode(node.Arguments[1], getterReg)
		if err != nil {
			return BadRegister, err
		}
	}

	// Compile setter function with correct name hint ("set #fieldName")
	setterReg := c.regAlloc.Alloc()
	*tempRegs = append(*tempRegs, setterReg)
	if funcLit, isFuncLit := node.Arguments[2].(*parser.FunctionLiteral); isFuncLit {
		funcConstIndex, freeSymbols, compileErr := c.compileFunctionLiteralStrict(funcLit, "set #"+nameArg.Value)
		if compileErr != nil {
			return BadRegister, compileErr
		}
		c.emitClosure(setterReg, funcConstIndex, funcLit, freeSymbols)
	} else {
		_, err = c.compileNode(node.Arguments[2], setterReg)
		if err != nil {
			return BadRegister, err
		}
	}

	// Add the branded field name to constants
	// Use branding to distinguish private fields across classes (e.g., Parent.#field vs Child.#field)
	brandedKey := c.getPrivateFieldKey(nameArg.Value)
	nameIdx := c.chunk.AddConstant(vm.String(brandedKey))

	debugPrintf("// DEBUG compilePrivateAccessorSetup: emitting OpSetPrivateAccessor for field '%s' (branded='%s', obj=R%d, getter=R%d, setter=R%d, nameIdx=%d)\n",
		nameArg.Value, brandedKey, objReg, getterReg, setterReg, nameIdx)

	// Emit a special opcode for setting up private accessors
	// We'll use OpSetPrivateAccessor: obj, getter, setter, nameIdx
	c.emitOpCode(vm.OpSetPrivateAccessor, line)
	c.emitByte(byte(objReg))
	c.emitByte(byte(getterReg))
	c.emitByte(byte(setterReg))
	c.emitUint16(nameIdx)

	// Return undefined as the result
	if hint == BadRegister {
		hint = c.regAlloc.Alloc()
		*tempRegs = append(*tempRegs, hint)
	}
	c.emitLoadUndefined(hint, line)
	return hint, nil
}

// compilePrivateMethodSetup compiles a synthetic __setPrivateMethod__ call
// This is generated by class compilation to set up private methods (not writable)
// Arguments: [name: string, method: function]
func (c *Compiler) compilePrivateMethodSetup(node *parser.CallExpression, objExpr parser.Expression, hint Register, tempRegs *[]Register) (Register, errors.PaseratiError) {
	line := node.Token.Line
	debugPrintf("// DEBUG compilePrivateMethodSetup: called\n")

	// Verify we have exactly 2 arguments
	if len(node.Arguments) != 2 {
		return BadRegister, NewCompileError(node, "__setPrivateMethod__ requires exactly 2 arguments")
	}

	// Compile the object (should be 'this')
	objReg := c.regAlloc.Alloc()
	*tempRegs = append(*tempRegs, objReg)
	_, err := c.compileNode(objExpr, objReg)
	if err != nil {
		return BadRegister, err
	}

	// Get the field name first (should be a string literal) so we can use it as name hint
	nameArg, ok := node.Arguments[0].(*parser.StringLiteral)
	if !ok {
		return BadRegister, NewCompileError(node.Arguments[0], "__setPrivateMethod__ name must be a string literal")
	}

	// Compile method function with correct name hint (#fieldName)
	methodReg := c.regAlloc.Alloc()
	*tempRegs = append(*tempRegs, methodReg)
	if funcLit, isFuncLit := node.Arguments[1].(*parser.FunctionLiteral); isFuncLit {
		// Compile with proper name hint so the function's .name property is "#fieldName"
		funcConstIndex, freeSymbols, compileErr := c.compileFunctionLiteralStrict(funcLit, "#"+nameArg.Value)
		if compileErr != nil {
			return BadRegister, compileErr
		}
		c.emitClosure(methodReg, funcConstIndex, funcLit, freeSymbols)
	} else {
		_, err = c.compileNode(node.Arguments[1], methodReg)
		if err != nil {
			return BadRegister, err
		}
	}

	// Add the branded field name to constants
	// Use branding to distinguish private methods across classes (e.g., Parent.#method vs Child.#method)
	brandedKey := c.getPrivateFieldKey(nameArg.Value)
	nameIdx := c.chunk.AddConstant(vm.String(brandedKey))

	debugPrintf("// DEBUG compilePrivateMethodSetup: emitting OpSetPrivateMethod for method '%s' (branded='%s', obj=R%d, method=R%d, nameIdx=%d)\n",
		nameArg.Value, brandedKey, objReg, methodReg, nameIdx)

	// Emit OpSetPrivateMethod: obj, method, nameIdx
	c.emitSetPrivateMethod(objReg, methodReg, nameIdx, line)

	// Return undefined as the result
	if hint == BadRegister {
		hint = c.regAlloc.Alloc()
		*tempRegs = append(*tempRegs, hint)
	}
	c.emitLoadUndefined(hint, line)
	return hint, nil
}

// compilePrivateMethodCopy compiles a synthetic __copyPrivateMethod__ call
// This copies a pre-compiled private method from the constructor to the instance.
// Per ECMAScript spec, private methods should be the same function object for all instances.
// Arguments: [name: string]
func (c *Compiler) compilePrivateMethodCopy(node *parser.CallExpression, objExpr parser.Expression, hint Register, tempRegs *[]Register) (Register, errors.PaseratiError) {
	line := node.Token.Line
	debugPrintf("// DEBUG compilePrivateMethodCopy: called\n")

	// Verify we have exactly 1 argument (the field name)
	if len(node.Arguments) != 1 {
		return BadRegister, NewCompileError(node, "__copyPrivateMethod__ requires exactly 1 argument")
	}

	// Get the field name (should be a string literal)
	nameArg, ok := node.Arguments[0].(*parser.StringLiteral)
	if !ok {
		return BadRegister, NewCompileError(node.Arguments[0], "__copyPrivateMethod__ name must be a string literal")
	}

	// Compile the object (should be 'this' - the instance)
	objReg := c.regAlloc.Alloc()
	*tempRegs = append(*tempRegs, objReg)
	_, err := c.compileNode(objExpr, objReg)
	if err != nil {
		return BadRegister, err
	}

	// Load new.target (the constructor) to get the pre-compiled method
	constructorReg := c.regAlloc.Alloc()
	*tempRegs = append(*tempRegs, constructorReg)
	c.emitLoadNewTarget(constructorReg, line)

	// Get the method from constructor using the storage key "__ipm_<brandedKey>"
	brandedKey := c.getPrivateFieldKey(nameArg.Value)
	storageKey := "__ipm_" + brandedKey
	storageKeyIdx := c.chunk.AddConstant(vm.String(storageKey))

	methodReg := c.regAlloc.Alloc()
	*tempRegs = append(*tempRegs, methodReg)
	c.emitGetProp(methodReg, constructorReg, storageKeyIdx, line)

	// Store the method on the instance using OpSetPrivateMethod
	nameIdx := c.chunk.AddConstant(vm.String(brandedKey))
	c.emitSetPrivateMethod(objReg, methodReg, nameIdx, line)

	debugPrintf("// DEBUG compilePrivateMethodCopy: copied method '%s' from constructor to instance\n", nameArg.Value)

	// Return undefined as the result
	if hint == BadRegister {
		hint = c.regAlloc.Alloc()
		*tempRegs = append(*tempRegs, hint)
	}
	c.emitLoadUndefined(hint, line)
	return hint, nil
}

// compileSuperConstructorCall compiles a super() constructor call
func (c *Compiler) compileSuperConstructorCall(node *parser.CallExpression, hint Register, tempRegs *[]Register) (Register, errors.PaseratiError) {
	// super() must be called inside a derived class constructor
	// We use the presence of compilingSuperClassName to verify this at compile time
	if c.compilingSuperClassName == "" {
		return BadRegister, NewCompileError(node, "super() call outside of derived class constructor")
	}

	// Check if any argument uses spread syntax
	hasSpread := c.hasSpreadArgument(node.Arguments)
	if hasSpread {
		// Use spread call mechanism for super(...args)
		return c.compileSpreadSuperCall(node, hint, tempRegs)
	}

	// Load the super constructor dynamically using OpGetSuperConstructor
	// Per ECMAScript spec, GetSuperConstructor() returns the [[Prototype]] of the
	// currently executing function, which can change at runtime via Object.setPrototypeOf
	superConstructorReg := c.regAlloc.Alloc()
	*tempRegs = append(*tempRegs, superConstructorReg)
	c.emitGetSuperConstructor(superConstructorReg, node.Token.Line)

	// Determine total argument count
	totalArgCount := c.determineTotalArgCount(node)

	// Allocate contiguous registers for the call: [function, arg1, arg2, ...]
	totalRegs := 1 + totalArgCount // function + arguments
	functionReg := c.regAlloc.AllocContiguous(totalRegs)
	for i := 0; i < totalRegs; i++ {
		*tempRegs = append(*tempRegs, functionReg+Register(i))
	}

	// Move parent constructor to function register
	c.emitMove(functionReg, superConstructorReg, node.Token.Line)

	// Use the standard argument compilation routine - this properly handles
	// all argument types including object literals with spread properties
	_, actualArgCount, err := c.compileArgumentsWithOptionalHandling(node, functionReg+1)
	if err != nil {
		return BadRegister, err
	}

	// super() creates the instance by calling the parent constructor
	// Use OpNew to create the instance (not OpCallMethod)
	// super() calls inherit new.target from the caller (for proper derived class construction)
	resultReg := c.regAlloc.Alloc()
	*tempRegs = append(*tempRegs, resultReg)
	c.emitNew(resultReg, functionReg, byte(actualArgCount), true, node.Token.Line)

	// Update 'this' to be the newly created instance
	c.emitSetThis(resultReg, node.Token.Line)

	// Per spec, instance field initializers run as part of evaluating the
	// SuperCall itself, immediately once 'this' is bound - not at some fixed
	// point relative to the statement super() happens to sit in. See #504.
	if err := c.emitPendingFieldInitializers(node.Token.Line); err != nil {
		return BadRegister, err
	}

	// Now load the current 'this' (which may have been updated) into hint
	c.emitLoadThis(hint, node.Token.Line)

	return hint, nil
}

// compileSpreadSuperCall compiles super(...args) with spread arguments
func (c *Compiler) compileSpreadSuperCall(node *parser.CallExpression, hint Register, tempRegs *[]Register) (Register, errors.PaseratiError) {
	// Load the super constructor dynamically using OpGetSuperConstructor
	// Per ECMAScript spec, GetSuperConstructor() returns the [[Prototype]] of the
	// currently executing function, which can change at runtime via Object.setPrototypeOf
	superConstructorReg := c.regAlloc.Alloc()
	*tempRegs = append(*tempRegs, superConstructorReg)
	c.emitGetSuperConstructor(superConstructorReg, node.Token.Line)

	// Check if this is the simple case: single spread argument
	isSingleSpread := len(node.Arguments) == 1
	var spreadArgReg Register

	if isSingleSpread {
		if spreadElement, isSpread := node.Arguments[0].(*parser.SpreadElement); isSpread {
			// Fast path: super(...arr) with single spread
			spreadArgReg = c.regAlloc.Alloc()
			*tempRegs = append(*tempRegs, spreadArgReg)
			_, err := c.compileNode(spreadElement.Argument, spreadArgReg)
			if err != nil {
				return BadRegister, err
			}
		} else {
			// Single non-spread arg shouldn't come here, but handle gracefully
			return BadRegister, NewCompileError(node, "internal error: compileSpreadSuperCall called without spread")
		}
	} else {
		// Complex case: multiple spreads or mixed regular/spread arguments
		// Build an array at runtime containing all arguments
		spreadArgReg = c.regAlloc.Alloc()
		*tempRegs = append(*tempRegs, spreadArgReg)

		arrayLiteral := &parser.ArrayLiteral{
			Elements: node.Arguments,
			Token:    node.Token,
		}

		_, err := c.compileArrayLiteral(arrayLiteral, spreadArgReg)
		if err != nil {
			return BadRegister, err
		}
	}

	// Use OpSpreadNew to create the instance with spread arguments
	// super() calls inherit new.target from the caller (for proper derived class construction)
	resultReg := c.regAlloc.Alloc()
	*tempRegs = append(*tempRegs, resultReg)
	c.emitSpreadNew(resultReg, superConstructorReg, spreadArgReg, true, node.Token.Line)

	// Update 'this' to be the newly created instance
	c.emitSetThis(resultReg, node.Token.Line)

	// See the matching comment in compileSuperConstructorCall (#504).
	if err := c.emitPendingFieldInitializers(node.Token.Line); err != nil {
		return BadRegister, err
	}

	// Now load the current 'this' (which has been updated) into hint
	c.emitLoadThis(hint, node.Token.Line)

	return hint, nil
}

// emitPendingFieldInitializers compiles this constructor's pending derived-
// class instance field/private-method/accessor initializers (see
// pendingFieldInitStatements), if any, at the current position - called
// right after a super()/super(...) call binds 'this' to the newly
// constructed instance, wherever in the constructor body that call actually
// is. A no-op when nothing is pending (a base class constructor, or a
// derived class with no instance fields - the overwhelmingly common case).
func (c *Compiler) emitPendingFieldInitializers(line int) errors.PaseratiError {
	if len(c.pendingFieldInitStatements) == 0 {
		return nil
	}
	// Reuse one scratch register across all of them, the same way a
	// BlockStatement compiles its own statement list into a shared hint.
	scratch := c.regAlloc.Alloc()
	defer c.regAlloc.Free(scratch)
	for _, stmt := range c.pendingFieldInitStatements {
		if _, err := c.compileNode(stmt, scratch); err != nil {
			return err
		}
	}
	return nil
}

// compileSpreadNewExpression compiles new Foo(...args) with spread arguments
func (c *Compiler) compileSpreadNewExpression(node *parser.NewExpression, hint Register, tempRegs *[]Register) (Register, errors.PaseratiError) {
	// Compile the constructor expression
	constructorReg := c.regAlloc.Alloc()
	*tempRegs = append(*tempRegs, constructorReg)
	_, err := c.compileNode(node.Constructor, constructorReg)
	if err != nil {
		return BadRegister, err
	}

	// Check if this is the simple case: single spread argument
	isSingleSpread := len(node.Arguments) == 1
	var spreadArgReg Register

	if isSingleSpread {
		if spreadElement, isSpread := node.Arguments[0].(*parser.SpreadElement); isSpread {
			// Fast path: new Foo(...arr) with single spread
			spreadArgReg = c.regAlloc.Alloc()
			*tempRegs = append(*tempRegs, spreadArgReg)
			_, err = c.compileNode(spreadElement.Argument, spreadArgReg)
			if err != nil {
				return BadRegister, err
			}
		} else {
			// Single non-spread arg shouldn't come here
			return BadRegister, NewCompileError(node, "internal error: compileSpreadNewExpression called without spread")
		}
	} else {
		// Complex case: multiple spreads or mixed regular/spread arguments
		// Build an array at runtime containing all arguments
		spreadArgReg = c.regAlloc.Alloc()
		*tempRegs = append(*tempRegs, spreadArgReg)

		arrayLiteral := &parser.ArrayLiteral{
			Elements: node.Arguments,
			Token:    node.Token,
		}

		_, err = c.compileArrayLiteral(arrayLiteral, spreadArgReg)
		if err != nil {
			return BadRegister, err
		}
	}

	// Use OpSpreadNew to create the instance with spread arguments
	// Regular new Constructor(...spread) calls don't inherit new.target from caller
	c.emitSpreadNew(hint, constructorReg, spreadArgReg, false, node.Token.Line)

	return hint, nil
}

// compileSuperMemberExpression compiles super.property and super[expr] access
func (c *Compiler) compileSuperMemberExpression(node *parser.MemberExpression, hint Register, tempRegs *[]Register) (Register, errors.PaseratiError) {
	// Per ECMAScript spec, super property access requires dedicated opcodes
	// because of dual-object semantics:
	// 1. Property lookup happens on super base (Object.getPrototypeOf([[HomeObject]]))
	// 2. Receiver binding ('this') uses the original object for getters/setters

	// Check if this is computed property access (super[expr])
	if computedKey, ok := node.Property.(*parser.ComputedPropertyName); ok {
		// Compile the property expression into a register
		propertyReg := c.regAlloc.Alloc()
		*tempRegs = append(*tempRegs, propertyReg)
		_, err := c.compileNode(computedKey.Expr, propertyReg)
		if err != nil {
			return BadRegister, err
		}

		// Use OpGetSuperComputed for super[expr]
		c.chunk.WriteOpCode(vm.OpGetSuperComputed, node.Token.Line)
		c.chunk.EmitByte(byte(hint))        // Destination register
		c.chunk.EmitByte(byte(propertyReg)) // Key register

		return hint, nil
	}

	// Static property access: super.property
	propertyName := c.extractPropertyName(node.Property)
	nameConstIdx := c.chunk.AddConstant(vm.String(propertyName))

	c.chunk.WriteOpCode(vm.OpGetSuper, node.Token.Line)
	c.chunk.EmitByte(byte(hint))      // Destination register
	c.chunk.WriteUint16(nameConstIdx) // Property name constant index

	return hint, nil
}

// compileYieldExpression compiles yield expressions in generator functions
func (c *Compiler) compileYieldExpression(node *parser.YieldExpression, hint Register) (Register, errors.PaseratiError) {
	// Manage temporary registers with automatic cleanup
	var tempRegs []Register
	defer func() {
		for _, reg := range tempRegs {
			c.regAlloc.Free(reg)
		}
	}()

	if node.Delegate {
		// yield* delegation - more complex compilation
		return c.compileYieldDelegation(node, hint)
	}

	// 1. Compile the value being yielded (if any)
	var valueReg Register
	if node.Value != nil {
		valueReg = c.regAlloc.Alloc()
		tempRegs = append(tempRegs, valueReg)
		_, err := c.compileNode(node.Value, valueReg)
		if err != nil {
			return BadRegister, err
		}
	} else {
		// yield with no value yields undefined
		valueReg = c.regAlloc.Alloc()
		tempRegs = append(tempRegs, valueReg)
		c.emitLoadUndefined(valueReg, node.Token.Line)
	}

	// In an async generator, `yield v` yields Await(v).
	if c.isAsync && c.isGenerator {
		c.emitOpCode(vm.OpAwait, node.Token.Line)
		c.emitByte(byte(valueReg))
		c.emitByte(byte(valueReg))
	}

	// 2. Emit OpYield instruction with both input and output registers
	// The VM will suspend execution, yield the value, and store sent value in hint register
	c.emitOpCode(vm.OpYield, node.Token.Line)
	c.emitByte(byte(valueReg)) // Value being yielded
	c.emitByte(byte(hint))     // Register to store sent value when resuming

	return hint, nil
}

// compileAwaitExpression compiles await expressions in async functions
func (c *Compiler) compileAwaitExpression(node *parser.AwaitExpression, hint Register) (Register, errors.PaseratiError) {
	// Manage temporary registers with automatic cleanup
	var tempRegs []Register
	defer func() {
		for _, reg := range tempRegs {
			c.regAlloc.Free(reg)
		}
	}()

	// 1. Compile the promise being awaited
	promiseReg := c.regAlloc.Alloc()
	tempRegs = append(tempRegs, promiseReg)
	_, err := c.compileNode(node.Argument, promiseReg)
	if err != nil {
		return BadRegister, err
	}

	// 2. Emit OpAwait instruction
	// The VM will suspend execution, wait for promise settlement, and store result in hint register
	c.emitOpCode(vm.OpAwait, node.Token.Line)
	c.emitByte(byte(hint))       // Register to store resolved value
	c.emitByte(byte(promiseReg)) // Promise being awaited

	return hint, nil
}

// compileYieldDelegation compiles yield* expressions which delegate to another iterator
func (c *Compiler) compileYieldDelegation(node *parser.YieldExpression, hint Register) (Register, errors.PaseratiError) {
	// Manage temporary registers with automatic cleanup
	var tempRegs []Register
	defer func() {
		for _, reg := range tempRegs {
			c.regAlloc.Free(reg)
		}
	}()

	// 1. Compile the iterable expression
	iterableReg := c.regAlloc.Alloc()
	tempRegs = append(tempRegs, iterableReg)
	_, err := c.compileNode(node.Value, iterableReg)
	if err != nil {
		return BadRegister, err
	}

	if c.isAsync && c.isGenerator {
		return c.compileAsyncYieldDelegation(iterableReg, hint, node.Token.Line), nil
	}

	// 2. Get the Symbol.iterator method
	symbolObjReg := c.regAlloc.Alloc()
	tempRegs = append(tempRegs, symbolObjReg)
	symIdx := c.GetOrAssignGlobalIndex("Symbol")
	c.emitGetGlobal(symbolObjReg, symIdx, node.Token.Line)

	iteratorMethodReg := c.regAlloc.Alloc()
	tempRegs = append(tempRegs, iteratorMethodReg)

	{
		// Sync generator: use Symbol.iterator
		propNameReg := c.regAlloc.Alloc()
		tempRegs = append(tempRegs, propNameReg)
		c.emitLoadNewConstant(propNameReg, vm.String("iterator"), node.Token.Line)
		iteratorKeyReg := c.regAlloc.Alloc()
		tempRegs = append(tempRegs, iteratorKeyReg)
		c.emitOpCode(vm.OpGetIndex, node.Token.Line)
		c.emitByte(byte(iteratorKeyReg))
		c.emitByte(byte(symbolObjReg))
		c.emitByte(byte(propNameReg))

		c.emitOpCode(vm.OpGetIndex, node.Token.Line)
		c.emitByte(byte(iteratorMethodReg))
		c.emitByte(byte(iterableReg))
		c.emitByte(byte(iteratorKeyReg))
	}

	// 3. Call the iterator method to get the iterator (preserve 'this' = iterable)
	iteratorReg := c.regAlloc.Alloc()
	tempRegs = append(tempRegs, iteratorReg)
	c.emitCallMethod(iteratorReg, iteratorMethodReg, iterableReg, 0, node.Token.Line)

	// 4. Set up loop variables
	sentValueReg := c.regAlloc.Alloc()
	tempRegs = append(tempRegs, sentValueReg)
	c.emitLoadUndefined(sentValueReg, node.Token.Line) // Initial sent value is undefined

	// 5. Loop: call iterator.next(sentValue) and yield the result
	loopStart := len(c.chunk.Code)

	// Get iterator.next method. OpCallMethod reads its arguments from funcReg+1
	// onwards, so the method register and the argument register MUST be
	// adjacent. Two separate Alloc() calls do not guarantee that: Alloc() pops
	// a LIFO free list, so once earlier statements in the generator have freed
	// registers, the "argument" would be read from whatever stale value happens
	// to live at nextMethodReg+1 (#267).
	nextMethodReg := c.regAlloc.AllocContiguous(2)
	argReg := nextMethodReg + 1
	tempRegs = append(tempRegs, nextMethodReg, argReg)
	nextConstIdx := c.chunk.AddConstant(vm.String("next"))
	c.emitGetProp(nextMethodReg, iteratorReg, nextConstIdx, node.Token.Line)

	// Copy sentValue into the argument register
	c.emitOpCode(vm.OpMove, node.Token.Line)
	c.emitByte(byte(argReg))
	c.emitByte(byte(sentValueReg))

	// Call iterator.next(sentValue) (preserve 'this' = iterator)
	// sentValueReg contains the value sent from the previous yield, or undefined on first call
	resultReg := c.regAlloc.Alloc()
	tempRegs = append(tempRegs, resultReg)
	c.emitCallMethod(resultReg, nextMethodReg, iteratorReg, 1, node.Token.Line)

	// Validate that iterator result is an object (required by ECMAScript spec)
	// Per §27.5.3.7 step 7: If Type(innerResult) is not Object, throw a TypeError exception.
	c.emitOpCode(vm.OpTypeGuardIteratorReturn, node.Token.Line)
	c.emitByte(byte(resultReg))

	// Get result.done
	doneReg := c.regAlloc.Alloc()
	tempRegs = append(tempRegs, doneReg)
	doneConstIdx := c.chunk.AddConstant(vm.String("done"))
	c.emitGetProp(doneReg, resultReg, doneConstIdx, node.Token.Line)

	// Jump to exit if done is truthy (exit loop)
	// First negate done, then jump if false (i.e., jump if done was originally true)
	notDoneReg := c.regAlloc.Alloc()
	tempRegs = append(tempRegs, notDoneReg)
	c.emitOpCode(vm.OpNot, node.Token.Line)
	c.emitByte(byte(notDoneReg))
	c.emitByte(byte(doneReg))

	// Now jump if notDone is false (i.e., done was true)
	exitLoopJump := c.emitPlaceholderJump(vm.OpJumpIfFalse, notDoneReg, node.Token.Line)

	// Yield the entire iterator result object as-is (preserving all properties including done)
	// Use OpYieldDelegated to avoid wrapping the result again
	c.emitOpCode(vm.OpYieldDelegated, node.Token.Line)
	c.emitByte(byte(resultReg))    // Iterator result object being yielded as-is
	c.emitByte(byte(sentValueReg)) // Register to store sent value when resuming
	c.emitByte(byte(iteratorReg))  // Delegated iterator for .return()/.throw() forwarding

	// Jump back to loop start
	c.emitBackwardJump(loopStart, node.Token.Line)

	// Done label: iterator is exhausted - patch the exit jump to come here
	c.patchJump(exitLoopJump)

	// Return the final value in hint register
	valueConstIdx := c.chunk.AddConstant(vm.String("value"))
	c.emitGetProp(hint, resultReg, valueConstIdx, node.Token.Line)

	return hint, nil
}

// compileOptionalIndexExpression compiles optional computed property access (e.g., obj?.[expr])
// It also handles continuation chains (e.g., obj?.[x].y.z) by short-circuiting the entire chain.
func (c *Compiler) compileOptionalIndexExpression(node *parser.OptionalIndexExpression, hint Register) (Register, errors.PaseratiError) {
	// Manage temporary registers with automatic cleanup
	var tempRegs []Register
	defer func() {
		for _, reg := range tempRegs {
			c.regAlloc.Free(reg)
		}
	}()

	// 1. Compile the object part
	objectReg := c.regAlloc.Alloc()
	tempRegs = append(tempRegs, objectReg)
	_, err := c.compileNode(node.Object, objectReg)
	if err != nil {
		return BadRegister, NewCompileError(node.Object, "error compiling object part of optional index expression").CausedBy(err)
	}

	// 2. Check if the object is null or undefined
	// If so, return undefined immediately (short-circuiting the entire chain)

	// Use efficient nullish check opcode
	isNullishReg := c.regAlloc.Alloc()
	tempRegs = append(tempRegs, isNullishReg)
	c.emitIsNullish(isNullishReg, objectReg, node.Token.Line)

	// If object is NOT nullish, jump to normal property access
	jumpToPropertyAccessPos := c.emitPlaceholderJump(vm.OpJumpIfFalse, isNullishReg, node.Token.Line)

	// Object IS nullish - return undefined using hint register
	c.emitLoadUndefined(hint, node.Token.Line)
	endJumpPos := c.emitPlaceholderJump(vm.OpJump, 0, node.Token.Line)

	// Object is not null/undefined - do normal computed property access
	c.patchJump(jumpToPropertyAccessPos)

	// 3. Compile the index expression
	indexReg := c.regAlloc.Alloc()
	tempRegs = append(tempRegs, indexReg)
	_, err = c.compileNode(node.Index, indexReg)
	if err != nil {
		return BadRegister, NewCompileError(node.Index, "error compiling index part of optional index expression").CausedBy(err)
	}

	// Determine result register
	indexResultReg := hint
	if node.Continuation != nil {
		indexResultReg = c.regAlloc.Alloc()
		tempRegs = append(tempRegs, indexResultReg)
	}

	// 4. Emit OpGetIndex for computed property access
	c.emitOpCode(vm.OpGetIndex, node.Token.Line)
	c.emitByte(byte(indexResultReg)) // Destination register
	c.emitByte(byte(objectReg))      // Object register
	c.emitByte(byte(indexReg))       // Index register

	// 5. Apply continuation chain if present
	// Pass objectReg as the receiver for method calls in the continuation (e.g.,
	// a?.[k]() needs `a` as `this`) - mirrors compileOptionalChainingExpression,
	// which does the same for the dot-access form (a?.b()).
	if node.Continuation != nil {
		_, err := c.compileOptionalContinuationWithReceiver(node.Continuation, indexResultReg, objectReg, hint, &tempRegs, node.Token.Line)
		if err != nil {
			return BadRegister, err
		}
	}

	// 6. Patch the end jump
	c.patchJump(endJumpPos)

	return hint, nil
}

// compileOptionalMethodCallArgs compiles the arguments of a method-style optional call
// (i.e. one with a `this` binding: obj.method?.(...), obj[key]?.(...), super.method?.(...))
// and emits the call itself. When any argument is a spread element, the arguments are
// collected into an array at runtime and OpSpreadCallMethod is used - mirroring how
// compileMultiSpreadCall handles the non-optional `obj.method(...args)` case; without this,
// a spread argument here would either fail to compile (a *parser.SpreadElement isn't a plain
// expression) or, in the array/index-callee shape, be silently mishandled.
func (c *Compiler) compileOptionalMethodCallArgs(node *parser.OptionalCallExpression, methodReg, thisReg, callResultReg Register, tempRegs *[]Register, line int) errors.PaseratiError {
	if c.hasSpreadArgument(node.Arguments) {
		arrayReg := c.regAlloc.Alloc()
		*tempRegs = append(*tempRegs, arrayReg)

		arrayLiteral := &parser.ArrayLiteral{
			Elements: node.Arguments,
			Token:    node.Token,
		}
		_, err := c.compileArrayLiteral(arrayLiteral, arrayReg)
		if err != nil {
			return NewCompileError(node, "error compiling spread arguments in optional call expression").CausedBy(err)
		}

		c.emitSpreadCallMethod(callResultReg, methodReg, thisReg, arrayReg, line)
		return nil
	}

	totalArgCount := len(node.Arguments)
	blockSize := 1 + totalArgCount
	funcCallReg := c.regAlloc.AllocContiguous(blockSize)
	for i := 0; i < blockSize; i++ {
		*tempRegs = append(*tempRegs, funcCallReg+Register(i))
	}
	c.emitMove(funcCallReg, methodReg, line)

	for i, arg := range node.Arguments {
		argReg := funcCallReg + Register(1+i)
		_, err := c.compileNode(arg, argReg)
		if err != nil {
			return NewCompileError(arg, "error compiling argument in optional call expression").CausedBy(err)
		}
	}

	c.emitCallMethod(callResultReg, funcCallReg, thisReg, byte(totalArgCount), line)
	return nil
}

// compileOptionalCallExpression compiles optional function calls (e.g., func?.())
func (c *Compiler) compileOptionalCallExpression(node *parser.OptionalCallExpression, hint Register) (Register, errors.PaseratiError) {
	// Manage temporary registers with automatic cleanup
	var tempRegs []Register
	defer func() {
		for _, reg := range tempRegs {
			c.regAlloc.Free(reg)
		}
	}()

	if callee := parser.UnwrapTypeAssertions(node.Function); callee != node.Function {
		erased := *node
		erased.Function = callee
		node = &erased
	}

	oldTailPos := c.inTailPosition
	c.inTailPosition = false

	// Check if the function is a member expression (e.g., obj.method?.())
	// In this case, we need to preserve `this` binding
	if memberExpr, isMember := node.Function.(*parser.MemberExpression); isMember {
		// Check if this is a super method optional call (super.method?.())
		if _, isSuperMethod := memberExpr.Object.(*parser.SuperExpression); isSuperMethod {
			// Super method optional call: super.method?.()
			// 1. Load 'this' (for the this binding when calling the super method)
			thisReg := c.regAlloc.Alloc()
			tempRegs = append(tempRegs, thisReg)
			c.emitLoadThis(thisReg, memberExpr.Token.Line)

			// 2. Get the method from super using OpGetSuper
			methodReg := c.regAlloc.Alloc()
			tempRegs = append(tempRegs, methodReg)
			propertyName := c.extractPropertyName(memberExpr.Property)
			nameConstIdx := c.chunk.AddConstant(vm.String(propertyName))
			c.chunk.WriteOpCode(vm.OpGetSuper, memberExpr.Token.Line)
			c.chunk.EmitByte(byte(methodReg))
			c.chunk.WriteUint16(nameConstIdx)

			// 3. Check if the method is null or undefined
			isNullishReg := c.regAlloc.Alloc()
			tempRegs = append(tempRegs, isNullishReg)
			c.emitIsNullish(isNullishReg, methodReg, node.Token.Line)

			// If method is NOT nullish, jump to method call
			jumpToCallPos := c.emitPlaceholderJump(vm.OpJumpIfFalse, isNullishReg, node.Token.Line)

			// Method IS nullish - return undefined
			c.emitLoadUndefined(hint, node.Token.Line)
			endJumpPos := c.emitPlaceholderJump(vm.OpJump, 0, node.Token.Line)

			// Method is not null/undefined - do method call with this binding
			c.patchJump(jumpToCallPos)

			// 4. Compile arguments (spread-aware) and emit the call
			if err := c.compileOptionalMethodCallArgs(node, methodReg, thisReg, hint, &tempRegs, node.Token.Line); err != nil {
				c.inTailPosition = oldTailPos
				return BadRegister, err
			}
			c.inTailPosition = oldTailPos

			// 5. Patch end jump
			c.patchJump(endJumpPos)

			return hint, nil
		}

		// Regular member expression method optional call: obj.method?.()
		// 1. Compile the object (this value)
		thisReg := c.regAlloc.Alloc()
		tempRegs = append(tempRegs, thisReg)
		_, err := c.compileNode(memberExpr.Object, thisReg)
		if err != nil {
			c.inTailPosition = oldTailPos
			return BadRegister, NewCompileError(memberExpr.Object, "error compiling object in optional call expression").CausedBy(err)
		}

		// 2. Get the method from the object (static property: obj.method?.())
		methodReg := c.regAlloc.Alloc()
		tempRegs = append(tempRegs, methodReg)
		propertyName := c.extractPropertyName(memberExpr.Property)
		nameConstIdx := c.chunk.AddConstant(vm.String(propertyName))
		c.emitGetProp(methodReg, thisReg, nameConstIdx, node.Token.Line)

		// 3. Check if the method is null or undefined
		isNullishReg := c.regAlloc.Alloc()
		tempRegs = append(tempRegs, isNullishReg)
		c.emitIsNullish(isNullishReg, methodReg, node.Token.Line)

		// If method is NOT nullish, jump to method call
		jumpToCallPos := c.emitPlaceholderJump(vm.OpJumpIfFalse, isNullishReg, node.Token.Line)

		// Method IS nullish - return undefined
		c.emitLoadUndefined(hint, node.Token.Line)
		endJumpPos := c.emitPlaceholderJump(vm.OpJump, 0, node.Token.Line)

		// Method is not null/undefined - do method call with this binding
		c.patchJump(jumpToCallPos)

		// Determine call result register - if there's a continuation, use temp; otherwise hint
		callResultReg := hint
		if node.Continuation != nil {
			callResultReg = c.regAlloc.Alloc()
			tempRegs = append(tempRegs, callResultReg)
		}

		// 4. Compile arguments (spread-aware) and emit the call with proper this binding
		if err := c.compileOptionalMethodCallArgs(node, methodReg, thisReg, callResultReg, &tempRegs, node.Token.Line); err != nil {
			c.inTailPosition = oldTailPos
			return BadRegister, err
		}
		c.inTailPosition = oldTailPos

		// 5. Apply continuation if present (e.g., the .c in obj.method?.().c)
		if node.Continuation != nil {
			_, err := c.compileOptionalContinuation(node.Continuation, callResultReg, hint, &tempRegs, node.Token.Line)
			if err != nil {
				return BadRegister, err
			}
		}

		// 6. Patch end jump
		c.patchJump(endJumpPos)

		return hint, nil
	}

	// Check if the function is an index expression (e.g., obj[key]?.())
	// In this case, we also need to preserve `this` binding
	if indexExpr, isIndex := node.Function.(*parser.IndexExpression); isIndex {
		// 1. Compile the object (this value)
		thisReg := c.regAlloc.Alloc()
		tempRegs = append(tempRegs, thisReg)
		_, err := c.compileNode(indexExpr.Left, thisReg)
		if err != nil {
			c.inTailPosition = oldTailPos
			return BadRegister, NewCompileError(indexExpr.Left, "error compiling object in optional call expression").CausedBy(err)
		}

		// 2. Compile the index expression
		indexReg := c.regAlloc.Alloc()
		tempRegs = append(tempRegs, indexReg)
		_, err = c.compileNode(indexExpr.Index, indexReg)
		if err != nil {
			c.inTailPosition = oldTailPos
			return BadRegister, NewCompileError(indexExpr.Index, "error compiling index in optional call expression").CausedBy(err)
		}

		// 3. Get the method using index
		methodReg := c.regAlloc.Alloc()
		tempRegs = append(tempRegs, methodReg)
		c.emitOpCode(vm.OpGetIndex, node.Token.Line)
		c.emitByte(byte(methodReg))
		c.emitByte(byte(thisReg))
		c.emitByte(byte(indexReg))

		// 4. Check if the method is null or undefined
		isNullishReg := c.regAlloc.Alloc()
		tempRegs = append(tempRegs, isNullishReg)
		c.emitIsNullish(isNullishReg, methodReg, node.Token.Line)

		// If method is NOT nullish, jump to method call
		jumpToCallPos := c.emitPlaceholderJump(vm.OpJumpIfFalse, isNullishReg, node.Token.Line)

		// Method IS nullish - return undefined
		c.emitLoadUndefined(hint, node.Token.Line)
		endJumpPos := c.emitPlaceholderJump(vm.OpJump, 0, node.Token.Line)

		// Method is not null/undefined - do method call with this binding
		c.patchJump(jumpToCallPos)

		// 5. Compile arguments (spread-aware) and emit the call with proper this binding
		if err := c.compileOptionalMethodCallArgs(node, methodReg, thisReg, hint, &tempRegs, node.Token.Line); err != nil {
			c.inTailPosition = oldTailPos
			return BadRegister, err
		}
		c.inTailPosition = oldTailPos

		// 6. Patch end jump
		c.patchJump(endJumpPos)

		return hint, nil
	}

	// Check if the function is an optional chaining expression (e.g., a?.b?.())
	// In this case, we need to preserve the base object as `this`
	if optChain, isOptChain := node.Function.(*parser.OptionalChainingExpression); isOptChain {
		// 1. Compile the base object (this value)
		thisReg := c.regAlloc.Alloc()
		tempRegs = append(tempRegs, thisReg)
		_, err := c.compileNode(optChain.Object, thisReg)
		if err != nil {
			c.inTailPosition = oldTailPos
			return BadRegister, NewCompileError(optChain.Object, "error compiling object in optional call expression").CausedBy(err)
		}

		// 2. If base is nullish, short-circuit to undefined (for the ?. in a?.b)
		jumpIfBaseNullish := c.emitPlaceholderJump(vm.OpJumpIfNullish, thisReg, node.Token.Line)

		// 3. Base is not nullish - get the method
		methodReg := c.regAlloc.Alloc()
		tempRegs = append(tempRegs, methodReg)
		propertyName := c.extractPropertyName(optChain.Property)
		nameConstIdx := c.chunk.AddConstant(vm.String(propertyName))
		c.emitGetProp(methodReg, thisReg, nameConstIdx, node.Token.Line)

		// 4. If method is nullish, short-circuit to undefined (for the ?. in ?.())
		jumpIfMethodNullish := c.emitPlaceholderJump(vm.OpJumpIfNullish, methodReg, node.Token.Line)

		// Determine call result register - if there's a continuation, use temp; otherwise hint
		callResultReg := hint
		if node.Continuation != nil {
			callResultReg = c.regAlloc.Alloc()
			tempRegs = append(tempRegs, callResultReg)
		}

		// 5. Method is not nullish - compile arguments (spread-aware) and call with this binding
		if err := c.compileOptionalMethodCallArgs(node, methodReg, thisReg, callResultReg, &tempRegs, node.Token.Line); err != nil {
			c.inTailPosition = oldTailPos
			return BadRegister, err
		}
		c.inTailPosition = oldTailPos

		// Apply continuation if present (e.g., the .c in a?.b?.().c)
		if node.Continuation != nil {
			_, err := c.compileOptionalContinuation(node.Continuation, callResultReg, hint, &tempRegs, node.Token.Line)
			if err != nil {
				return BadRegister, err
			}
		}

		endJumpPos := c.emitPlaceholderJump(vm.OpJump, 0, node.Token.Line)

		// Patch the nullish short-circuit jumps
		c.patchJump(jumpIfBaseNullish)
		c.patchJump(jumpIfMethodNullish)
		c.emitLoadUndefined(hint, node.Token.Line)

		c.patchJump(endJumpPos)
		return hint, nil
	}

	// Regular function (not a member expression) - no special this binding needed
	// Check if arguments contain spread
	hasSpread := c.hasSpreadArgument(node.Arguments)

	// 1. Compile the function part
	functionReg := c.regAlloc.Alloc()
	tempRegs = append(tempRegs, functionReg)
	_, err := c.compileNode(node.Function, functionReg)
	if err != nil {
		c.inTailPosition = oldTailPos
		return BadRegister, NewCompileError(node.Function, "error compiling function part of optional call expression").CausedBy(err)
	}

	// 2. Check if the function is null or undefined
	isNullishReg := c.regAlloc.Alloc()
	tempRegs = append(tempRegs, isNullishReg)
	c.emitIsNullish(isNullishReg, functionReg, node.Token.Line)

	// If function is NOT nullish, jump to normal function call
	jumpToCallPos := c.emitPlaceholderJump(vm.OpJumpIfFalse, isNullishReg, node.Token.Line)

	// Function IS nullish - return undefined using hint register
	c.emitLoadUndefined(hint, node.Token.Line)
	endJumpPos := c.emitPlaceholderJump(vm.OpJump, 0, node.Token.Line)

	// Function is not null/undefined - do the call
	c.patchJump(jumpToCallPos)

	// Determine the call result register - if there's a continuation, use temp; otherwise hint
	callResultReg := hint
	if node.Continuation != nil {
		callResultReg = c.regAlloc.Alloc()
		tempRegs = append(tempRegs, callResultReg)
	}

	if hasSpread {
		// Handle spread arguments by building an array and using OpSpreadCall
		spreadArgReg := c.regAlloc.Alloc()
		tempRegs = append(tempRegs, spreadArgReg)

		// Build array literal containing all arguments (spread will be expanded)
		arrayLiteral := &parser.ArrayLiteral{
			Token:    node.Token,
			Elements: node.Arguments,
		}
		_, err := c.compileArrayLiteral(arrayLiteral, spreadArgReg)
		if err != nil {
			c.inTailPosition = oldTailPos
			return BadRegister, NewCompileError(node, "error compiling spread arguments").CausedBy(err)
		}

		// Emit spread call
		c.emitSpreadCall(callResultReg, functionReg, spreadArgReg, node.Token.Line)
	} else {
		// Regular arguments without spread
		totalArgCount := len(node.Arguments)

		// Allocate contiguous block for function + all arguments
		blockSize := 1 + totalArgCount
		funcCallReg := c.regAlloc.AllocContiguous(blockSize)
		for i := 0; i < blockSize; i++ {
			tempRegs = append(tempRegs, funcCallReg+Register(i))
		}

		// Move the function to the first register of the call block
		c.emitMove(funcCallReg, functionReg, node.Token.Line)

		// Compile arguments directly into their target positions
		for i, arg := range node.Arguments {
			argReg := funcCallReg + Register(1+i)
			_, err := c.compileNode(arg, argReg)
			if err != nil {
				c.inTailPosition = oldTailPos
				return BadRegister, NewCompileError(arg, "error compiling argument in optional call expression").CausedBy(err)
			}
		}

		// Emit regular function call
		c.emitCall(callResultReg, funcCallReg, byte(totalArgCount), node.Token.Line)
	}
	c.inTailPosition = oldTailPos

	// Apply continuation if present (e.g., the .c in f?.().c)
	if node.Continuation != nil {
		_, err := c.compileOptionalContinuation(node.Continuation, callResultReg, hint, &tempRegs, node.Token.Line)
		if err != nil {
			return BadRegister, err
		}
	}

	// Patch the end jump
	c.patchJump(endJumpPos)

	return hint, nil
}

// compileDirectEval handles direct eval calls: eval(code) or eval(...spread)
// Direct eval is distinguished from indirect eval by the parser (IsDirectEval flag).
// Per ECMAScript, eval(...spread) is still a direct eval - we evaluate all arguments
// with spread semantics, then use only the first element.
// It generates OpDirectEval which allows the VM to:
// 1. Inherit strict mode from the caller
// 2. Access the caller's local scope (Phase 3)
func (c *Compiler) compileDirectEval(node *parser.CallExpression, hint Register, tempRegs *[]Register) (Register, errors.PaseratiError) {
	line := node.Token.Line

	// `eval` itself may be a binding a direct eval created (`eval("var eval
	// = f")`); calling that is an ordinary call (compile_eval_env.go).
	if res, handled, err := c.compileEvalCalleeFromEnv(node, hint); handled {
		return res, err
	}

	// Mark that this function contains direct eval - needs scope descriptor
	c.hasDirectEval = true
	// If we're in a default parameter expression, mark it specially
	// This is needed for proper EvalDeclarationInstantiation checks (var arguments conflicts)
	if c.inDefaultParamScope {
		c.hasEvalInDefaultParam = true
	}
	// If we're in a class field initializer, mark it specially
	// This is needed for "Additional Early Error Rules for Eval Inside Initializer"
	if c.isClassFieldInitializer {
		c.hasEvalInFieldInitializer = true
	}

	// Check if we have spread arguments
	hasSpread := c.hasSpreadArgument(node.Arguments)

	if hasSpread {
		// Per ECMAScript 12.3.4.1: For direct eval with spread, we:
		// 1. Evaluate ArgumentListEvaluation (which handles spread)
		// 2. If argList has no elements, return undefined
		// 3. Use the first element of argList as evalText

		// Build the arguments array using the same pattern as compileMultiSpreadCall
		argsArrayReg := c.regAlloc.Alloc()
		*tempRegs = append(*tempRegs, argsArrayReg)

		// Create an array literal node to compile (handles spread elements automatically)
		arrayLiteral := &parser.ArrayLiteral{
			Elements: node.Arguments,
			Token:    node.Token,
		}

		_, err := c.compileArrayLiteral(arrayLiteral, argsArrayReg)
		if err != nil {
			return BadRegister, err
		}

		// Get the first element (index 0) from the array
		codeReg := c.regAlloc.Alloc()
		*tempRegs = append(*tempRegs, codeReg)
		zeroReg := c.regAlloc.Alloc()
		*tempRegs = append(*tempRegs, zeroReg)
		c.emitLoadNewConstant(zeroReg, vm.IntegerValue(0), line)
		c.emitOpCode(vm.OpGetIndex, line)
		c.emitByte(byte(codeReg))      // dest
		c.emitByte(byte(argsArrayReg)) // array
		c.emitByte(byte(zeroReg))      // index

		// Emit OpDirectEval with the first element
		c.recordEvalSiteLexicals()
		c.chunk.WriteOpCode(vm.OpDirectEval, line)
		c.chunk.EmitByte(byte(hint))
		c.chunk.EmitByte(byte(codeReg))

		return hint, nil
	}

	// Non-spread case: Direct eval takes exactly one argument (the code string)
	// If no arguments, it returns undefined
	// If more than one argument, extra arguments are ignored
	if len(node.Arguments) == 0 {
		// eval() with no arguments returns undefined
		c.emitLoadUndefined(hint, line)
		return hint, nil
	}

	// Compile the code argument
	codeReg := c.regAlloc.Alloc()
	*tempRegs = append(*tempRegs, codeReg)
	_, err := c.compileNode(node.Arguments[0], codeReg)
	if err != nil {
		return BadRegister, err
	}

	// Emit OpDirectEval: result in hint, code string in codeReg
	c.recordEvalSiteLexicals()
	c.chunk.WriteOpCode(vm.OpDirectEval, line)
	c.chunk.EmitByte(byte(hint))
	c.chunk.EmitByte(byte(codeReg))

	return hint, nil
}

// calleeDescription renders a callee the way V8's "is not a function"
// message does: identifiers, `this` and dotted member chains as written,
// anything else as "(intermediate value)". Empty when the result would be
// unhelpfully long.
func calleeDescription(expr parser.Expression) string {
	var b strings.Builder
	var walk func(e parser.Expression) bool
	walk = func(e parser.Expression) bool {
		switch n := e.(type) {
		case *parser.Identifier:
			b.WriteString(n.Value)
		case *parser.ThisExpression:
			b.WriteString("this")
		case *parser.SuperExpression:
			b.WriteString("super")
		case *parser.MemberExpression:
			if !walk(n.Object) {
				return false
			}
			switch prop := n.Property.(type) {
			case *parser.Identifier:
				b.WriteString("." + prop.Value)
			default:
				return false
			}
		case *parser.IndexExpression:
			if !walk(n.Left) {
				return false
			}
			switch idx := n.Index.(type) {
			case *parser.StringLiteral:
				b.WriteString("." + idx.Value)
			case *parser.Identifier:
				b.WriteString("[" + idx.Value + "]")
			case *parser.NumberLiteral:
				b.WriteString(fmt.Sprintf("[%v]", idx.Value))
			default:
				b.WriteString("[...]")
			}
		case *parser.TypeAssertionExpression, *parser.NonNullExpression, *parser.SatisfiesExpression:
			return walk(parser.UnwrapTypeAssertions(e))
		default:
			b.WriteString("(intermediate value)")
		}
		return true
	}
	if !walk(expr) || b.Len() > 80 {
		return ""
	}
	return b.String()
}
