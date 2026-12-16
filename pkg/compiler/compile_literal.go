package compiler

import (
	"fmt"
	"strings"

	"github.com/nooga/paserati/pkg/errors"
	"github.com/nooga/paserati/pkg/parser"
	"github.com/nooga/paserati/pkg/vm"
)

// isFutureReservedWord checks if an identifier is a FutureReservedWord
// These are reserved in strict mode but allowed as identifiers in non-strict mode
// Note: 'yield' and 'let' are handled specially by the parser and are not included here
var futureReservedWords = map[string]bool{
	"implements": true,
	"interface":  true,
	"package":    true,
	"private":    true,
	"protected":  true,
	"public":     true,
	"static":     true,
}

func isFutureReservedWord(name string) bool {
	return futureReservedWords[name]
}

// compileArrowFunctionLiteral compiles an arrow function literal expression.
func (c *Compiler) compileArrowFunctionLiteral(node *parser.ArrowFunctionLiteral, hint Register) (Register, errors.PaseratiError) {
	// 1. Create a compiler for the function scope
	funcCompiler := newFunctionCompiler(c)
	funcCompiler.compilingFuncName = "" // Arrow functions have empty name by default (per ECMAScript spec)
	funcCompiler.isArrowFunction = true // Arrow functions don't have own 'arguments' binding
	// Arrow functions inherit new.target availability from enclosing scope
	funcCompiler.isIndirectEval = c.isIndirectEval
	funcCompiler.newTargetAvailable = c.newTargetAvailable

	// 1.5. Check for 'use strict' directive in arrow function body (if it's a block statement)
	if blockBody, ok := node.Body.(*parser.BlockStatement); ok {
		if hasStrictDirective(blockBody) {
			funcCompiler.chunk.IsStrict = true
			debugPrintf("// [compileArrowFunctionLiteral] Detected 'use strict' directive in arrow function body\n")
		}
	}

	// 2. Define parameters in the function's symbol table
	// Track seen parameter names for duplicate detection in strict mode
	seenArrowParams := make(map[string]bool)
	// registerParamCount tracks how many of (named params, then rest param)
	// ended up register-bound, in order - see FunctionObject.NumRegisterParams
	// (paserati#467). Equals len(node.Parameters)+1(if rest) unless spilling
	// was needed.
	registerParamCount := 0

	for _, p := range node.Parameters {
		// Strict mode validation: cannot use 'eval' or 'arguments' as parameter names
		if funcCompiler.chunk.IsStrict && (p.Name.Value == "eval" || p.Name.Value == "arguments") {
			funcCompiler.addErrorWithCode(p.Name, errors.TS1100, fmt.Sprintf("Invalid use of '%s' in strict mode.", p.Name.Value))
			// Continue defining it to avoid cascading errors
		}

		// Strict mode validation: FutureReservedWords cannot be used as parameter names
		if funcCompiler.chunk.IsStrict && isFutureReservedWord(p.Name.Value) {
			funcCompiler.addError(p.Name, fmt.Sprintf("SyntaxError: Unexpected strict mode reserved word '%s'", p.Name.Value))
		}

		// Strict mode validation: duplicate parameter names are forbidden
		if funcCompiler.chunk.IsStrict {
			if seenArrowParams[p.Name.Value] {
				funcCompiler.addError(p.Name, fmt.Sprintf("SyntaxError: Duplicate parameter name '%s' not allowed in strict mode", p.Name.Value))
			}
			seenArrowParams[p.Name.Value] = true
		}

		// --- FIX: Access Name field ---
		// Bind to a register, or (paserati#467) a spill slot once the
		// register budget reserved for parameters is exhausted.
		_, usedRegister := funcCompiler.defineParamOrSpill(p.Name.Value)
		if usedRegister {
			registerParamCount++
		}
	}

	// 2.4. Reserve the rest parameter's slot (if present) right here,
	// before default-parameter compilation below gets a chance to allocate
	// and free its own temporary registers. When register-bound, the VM
	// hard-codes the rest array's destination as register index
	// `calleeFunc.Arity` (the count of named parameters) rather than
	// looking up wherever the compiler happened to put it - see the
	// matching comment on compileFunctionLiteralWithOptions's own step 2.4
	// for the full explanation (#443 investigation). That is only correct
	// if this is the very next register handed out after the named
	// parameters above, with nothing freed in between for the allocator to
	// recycle instead. A spilled rest parameter has no such positional
	// requirement (see bindPositionalParams, call.go), but is reserved here
	// too for symmetry and so registerParamCount stays accurate.
	var restParamReg Register
	var restParamSpillIdx uint16
	var restParamIsSpilled bool
	haveRestParam := node.RestParameter != nil
	if haveRestParam {
		restParamReg, restParamSpillIdx, restParamIsSpilled = funcCompiler.reserveRestParamSlot()
		if !restParamIsSpilled {
			registerParamCount++
		}
	}

	// 3. Handle default parameters
	// Build parameter list for TDZ checking
	funcCompiler.parameterList = make([]string, len(node.Parameters))
	for i, p := range node.Parameters {
		funcCompiler.parameterList[i] = p.Name.Value
	}

	for paramIdx, param := range node.Parameters {
		if param.DefaultValue != nil {
			// Get the parameter's symbol (register- or, paserati#467,
			// spill-slot-bound)
			symbol, _, exists := funcCompiler.currentSymbolTable.Resolve(param.Name.Value)
			if !exists {
				// This should not happen if parameter definition worked correctly
				funcCompiler.addError(param.Name, fmt.Sprintf("parameter %s not found in symbol table", param.Name.Value))
				continue
			}
			// Set TDZ tracking: parameters at index >= paramIdx are in TDZ
			funcCompiler.emitParamDefault(symbol, param.DefaultValue, paramIdx, param.Token.Line, param.DefaultValue, param.Name.Value)
		}
	}

	// 4. Handle rest parameter (if present)
	// The register itself was already reserved at step 2.4, before default-
	// value temp registers could get in its way.
	if haveRestParam {
		restParamName := "__rest__"
		if node.RestParameter.Name != nil {
			restParamName = node.RestParameter.Name.Value
		}
		// Handle both simple rest parameters (...args) and destructured (...[x, y])
		if node.RestParameter.Name != nil || node.RestParameter.Pattern != nil {
			if restParamIsSpilled {
				funcCompiler.currentSymbolTable.DefineSpilled(restParamName, restParamSpillIdx)
				debugPrintf("// [Compiler] Rest parameter '%s' defined in spill slot %d\n", restParamName, restParamSpillIdx)
			} else {
				funcCompiler.currentSymbolTable.Define(restParamName, restParamReg)
				debugPrintf("// [Compiler] Rest parameter '%s' defined in R%d\n", restParamName, restParamReg)
			}
		}
	}

	// 5. Compile the function body
	funcCompiler.setupEvalEnv(node.Body, node.Token.Line)
	var returnReg Register
	var implicitReturnNeeded bool
	switch bodyNode := node.Body.(type) {
	case *parser.BlockStatement:
		bodyResultReg := funcCompiler.regAlloc.Alloc()
		// Mark that we're compiling the function body BlockStatement itself
		funcCompiler.isCompilingFunctionBody = true
		_, err := funcCompiler.compileNode(bodyNode, bodyResultReg)
		funcCompiler.isCompilingFunctionBody = false
		funcCompiler.regAlloc.Free(bodyResultReg)
		if err != nil {
			funcCompiler.errors = append(funcCompiler.errors, err)
		}
		implicitReturnNeeded = false // Block handles its own returns or falls through
	case parser.Expression:
		returnReg = funcCompiler.regAlloc.Alloc()
		_, err := funcCompiler.compileNode(bodyNode, returnReg)
		if err != nil {
			funcCompiler.errors = append(funcCompiler.errors, err)
			returnReg = 0 // Indicate error or inability to get result reg
		}
		implicitReturnNeeded = true // Expression body needs implicit return
	default:
		funcCompiler.errors = append(funcCompiler.errors, NewCompileError(node, fmt.Sprintf("invalid body type %T for arrow function", node.Body)))
		implicitReturnNeeded = false
	}
	if implicitReturnNeeded {
		funcCompiler.emitReturn(returnReg, node.Token.Line)
		funcCompiler.regAlloc.Free(returnReg)
	}

	// Add final implicit return for the function (catches paths that don't hit explicit/implicit returns)
	funcCompiler.emitFinalReturn(node.Token.Line) // Use arrow token line number

	// Collect errors from sub-compilation
	if len(funcCompiler.errors) > 0 {
		c.errors = append(c.errors, funcCompiler.errors...)
		// Continue even with errors to potentially catch more issues
	}

	// Get captured free variables and required register count
	if funcCompiler.hasDirectEval {
		c.captureVisibleForEval(funcCompiler)
	}
	freeSymbols := funcCompiler.freeSymbols
	regSize := funcCompiler.regAlloc.MaxRegs()
	functionChunk := funcCompiler.chunk

	// Generate scope descriptor if this arrow function contains direct eval
	if funcCompiler.hasDirectEval {
		functionChunk.ScopeDesc = funcCompiler.generateScopeDescriptor()
		debugPrintf("// [Compiler] Arrow function has direct eval, generated scope descriptor with %d locals\n",
			len(functionChunk.ScopeDesc.LocalNames))
	}

	// <<< ADDED: Debug dump function bytecode >>>
	if debugCompiler {
		fmt.Printf("\n=== Function Bytecode: %s ===\n", funcCompiler.compilingFuncName)
		fmt.Print(functionChunk.DisassembleChunk(funcCompiler.compilingFuncName))
		fmt.Printf("=== END %s ===\n\n", funcCompiler.compilingFuncName)
	}
	// <<< END ADDED >>>

	// 6. Create the function object directly using vm.NewFunction
	// Arity: total parameters excluding 'this' (for VM register allocation)
	// Length: params before first default (for ECMAScript function.length property)
	arity := 0
	length := 0
	seenDefault := false
	for _, param := range node.Parameters {
		if param.IsThis {
			continue
		}
		arity++
		if !seenDefault && param.DefaultValue == nil {
			length++
		} else {
			seenDefault = true
		}
	}
	arrowName := ""                                                                                                                                                                           // Arrow functions have empty name by default (per ECMAScript spec)
	functionChunk.NumSpillSlots = int(funcCompiler.nextSpillSlot)                                                                                                                             // Set spill slots needed
	funcValue := vm.NewFunction(arity, length, len(freeSymbols), int(regSize), node.RestParameter != nil, arrowName, functionChunk, false, node.IsAsync, true, funcCompiler.hasLocalCaptures) // isArrowFunction = true
	funcValue.AsFunction().SourceText = c.sourceTextOf(node)
	funcValue.AsFunction().NumRegisterParams = registerParamCount                                                                                                                            // paserati#467: how many of Arity(+rest) landed in registers vs spill slots
	constIdx := c.chunk.AddConstant(funcValue)

	// 8. Emit OpClosure in the *enclosing* compiler (c) - result goes to hint register
	// (OpClosure16 for >255 upvalues — byte(count) would truncate and leave the
	// extra descriptors to be decoded as opcodes; mirrors emitClosure.)
	debugPrintf("// [Closure %s] Using hint register: R%d\n", funcCompiler.compilingFuncName, hint)
	upvalueCount := len(freeSymbols)
	if upvalueCount > 255 {
		c.emitOpCode(vm.OpClosure16, node.Token.Line)
		c.emitByte(byte(hint))
		c.emitUint16(constIdx)                // Operand 1: Constant index of the function blueprint
		c.emitByte(byte(upvalueCount >> 8))   // Operand 2: upvalue count, high byte
		c.emitByte(byte(upvalueCount & 0xFF)) // Operand 2: upvalue count, low byte
	} else {
		c.emitOpCode(vm.OpClosure, node.Token.Line)
		c.emitByte(byte(hint))
		c.emitUint16(constIdx)         // Operand 1: Constant index of the function blueprint
		c.emitByte(byte(upvalueCount)) // Operand 2: Number of upvalues to capture
	}

	// Emit operands for each upvalue
	for i, freeSym := range freeSymbols {
		debugPrintf("// [Closure Loop %s] Checking freeSym[%d]: %s (Reg %d) against funcNameForLookup: '%s'\n", funcCompiler.compilingFuncName, i, freeSym.Name, freeSym.Register, funcCompiler.compilingFuncName)

		// --- Check for self-capture first (Simplified Check) ---
		// If a free symbol has nilRegister, it MUST be the temporary one
		// added for recursion resolution. It signifies self-capture.
		if freeSym.Register == nilRegister {
			// This is the special self-capture case identified during body compilation.
			debugPrintf("// [Closure SelfCapture %s] Symbol '%s' has nilRegister. Emitting isLocal=1, index=hint=R%d\n", funcCompiler.compilingFuncName, freeSym.Name, hint)
			c.emitByte(1)          // isLocal = true (capture from the stack where the closure will be placed)
			c.emitByte(byte(hint)) // Index = the hint register of OpClosure
			continue               // Skip the normal lookup below
		}
		// --- END Check ---

		// Resolve the symbol again in the *enclosing* compiler's context
		// (This part should now only run for *non-recursive* free variables)
		enclosingSymbol, enclosingTable, found := c.currentSymbolTable.Resolve(freeSym.Name)
		if !found {
			// This should theoretically not happen if it was resolved during body compilation
			// but handle defensively.
			panic(fmt.Sprintf("compiler internal error: free variable %s not found in enclosing scope during closure creation", freeSym.Name))
		}

		// Check if the variable is in the current compiler's scope chain (local capture)
		// vs in an enclosing compiler's scope chain (upvalue capture).
		// isInCurrentScopeChain walks the Outer chain but stops at scopeBoundary
		// to avoid crossing into parent compiler scopes.
		isInCurrentScope := c.isInCurrentScopeChain(enclosingTable)

		if isInCurrentScope {
			// The free variable is within the enclosing function's scope (possibly in an outer block).
			// Mark that this function has locals captured by a nested closure
			c.hasLocalCaptures = true
			if enclosingSymbol.IsSpilled {
				// Spilled variable: capture from spill slot
				debugPrintf("// [Closure Loop %s] Free '%s' is SPILLED (slot %d), emitting capture from spill\n", funcCompiler.compilingFuncName, freeSym.Name, enclosingSymbol.SpillIndex)
				if enclosingSymbol.SpillIndex <= 255 {
					c.emitByte(2) // isLocal = 2 means spill slot (8-bit index)
					c.emitByte(byte(enclosingSymbol.SpillIndex))
				} else {
					c.emitByte(3) // isLocal = 3 means spill slot (16-bit index)
					c.emitUint16(enclosingSymbol.SpillIndex)
				}
			} else {
				debugPrintf("// [Closure Loop %s] Free '%s' is in current function's scope chain. Emitting isLocal=1, index=R%d\n", funcCompiler.compilingFuncName, freeSym.Name, enclosingSymbol.Register)
				c.emitByte(1) // isLocal = true
				// Capture the value from the enclosing scope's actual register.
				// PinCapture keeps block-exit reclamation from handing the
				// register to a later statement while this upvalue still
				// points at it (paserati#531) - see emitClosureGeneric.
				c.regAlloc.PinCapture(enclosingSymbol.Register)
				c.emitByte(byte(enclosingSymbol.Register)) // Index = register index
			}
		} else {
			// The free variable is in an outer function's scope (grandparent or beyond).
			// It must be a free variable in the enclosing function as well.
			// We need to capture it from the enclosing scope's upvalues.
			enclosingFreeIndex := c.addFreeSymbol(node, &enclosingSymbol)
			debugPrintf("// [Closure Loop %s] Free '%s' is in outer function scope. Emitting isLocal=0, index=%d\n", funcCompiler.compilingFuncName, freeSym.Name, enclosingFreeIndex)
			if enclosingFreeIndex > 255 {
				c.emitByte(byte(CaptureFromUpvalue16)) // 16-bit upvalue index (mirrors emitClosure)
				c.emitByte(byte(enclosingFreeIndex >> 8))
				c.emitByte(byte(enclosingFreeIndex & 0xFF))
			} else {
				c.emitByte(0)                        // isLocal = false
				c.emitByte(byte(enclosingFreeIndex)) // Index = upvalue index in enclosing scope
			}
		}
	}

	return hint, nil // Return hint register with the closure
}

// compileArrowFunctionWithName compiles an arrow function with a custom name hint
// This is used for function name inference in destructuring defaults
func (c *Compiler) compileArrowFunctionWithName(node *parser.ArrowFunctionLiteral, nameHint string) (uint16, []*Symbol, errors.PaseratiError) {
	// Most of this is copied from compileArrowFunctionLiteral, but with name support
	funcCompiler := newFunctionCompiler(c)
	funcCompiler.compilingFuncName = nameHint // Use the provided name instead of "<arrow>"
	funcCompiler.isArrowFunction = true       // Arrow functions don't have own 'arguments' binding
	// Arrow functions inherit new.target availability from enclosing scope
	funcCompiler.isIndirectEval = c.isIndirectEval
	funcCompiler.newTargetAvailable = c.newTargetAvailable

	// Define parameters: register-bound, or (paserati#467) spill-slot-bound
	// once the register budget reserved for parameters is exhausted.
	registerParamCount := 0
	for _, p := range node.Parameters {
		if _, usedRegister := funcCompiler.defineParamOrSpill(p.Name.Value); usedRegister {
			registerParamCount++
		}
	}

	// Reserve the rest parameter's slot (if present) right here, before
	// default-parameter compilation below gets a chance to allocate and
	// free its own temporary registers - see compileFunctionLiteralWithOptions's
	// step 2.4 for the full explanation of why this ordering matters (#443
	// investigation): when register-bound, the VM hard-codes the rest
	// array's destination as register index `calleeFunc.Arity`, which is
	// only correct if this is the very next register handed out after the
	// named parameters above.
	var restParamReg Register
	var restParamSpillIdx uint16
	var restParamIsSpilled bool
	haveRestParam := node.RestParameter != nil
	if haveRestParam {
		restParamReg, restParamSpillIdx, restParamIsSpilled = funcCompiler.reserveRestParamSlot()
		if !restParamIsSpilled {
			registerParamCount++
		}
	}

	// Handle default parameters (same as original)
	// Build parameter list for TDZ checking
	funcCompiler.parameterList = make([]string, len(node.Parameters))
	for i, p := range node.Parameters {
		funcCompiler.parameterList[i] = p.Name.Value
	}

	for paramIdx, param := range node.Parameters {
		if param.DefaultValue != nil {
			symbol, _, exists := funcCompiler.currentSymbolTable.Resolve(param.Name.Value)
			if !exists {
				funcCompiler.addError(param.Name, fmt.Sprintf("parameter %s not found in symbol table", param.Name.Value))
				continue
			}
			// Set TDZ tracking: parameters at index >= paramIdx are in TDZ
			funcCompiler.emitParamDefault(symbol, param.DefaultValue, paramIdx, param.Token.Line, param.DefaultValue, param.Name.Value)
		}
	}

	// Handle rest parameter (same as original)
	// The slot itself was already reserved above, before default-value
	// temp registers could get in its way.
	if haveRestParam {
		restParamName := "__rest__"
		if node.RestParameter.Name != nil {
			restParamName = node.RestParameter.Name.Value
		}
		if node.RestParameter.Name != nil || node.RestParameter.Pattern != nil {
			if restParamIsSpilled {
				funcCompiler.currentSymbolTable.DefineSpilled(restParamName, restParamSpillIdx)
			} else {
				funcCompiler.currentSymbolTable.Define(restParamName, restParamReg)
			}
		}
		// Rest parameter collection is handled at runtime during function call
	}

	// Compile body - handle block vs expression bodies differently
	funcCompiler.setupEvalEnv(node.Body, node.Token.Line)
	var returnReg Register
	var implicitReturnNeeded bool
	switch bodyNode := node.Body.(type) {
	case *parser.BlockStatement:
		bodyResultReg := funcCompiler.regAlloc.Alloc()
		funcCompiler.isCompilingFunctionBody = true
		_, err := funcCompiler.compileNode(bodyNode, bodyResultReg)
		funcCompiler.isCompilingFunctionBody = false
		funcCompiler.regAlloc.Free(bodyResultReg)
		if err != nil {
			funcCompiler.addError(node.Body, "error compiling arrow function body")
		}
		implicitReturnNeeded = false // Block handles its own returns or falls through
	case parser.Expression:
		returnReg = funcCompiler.regAlloc.Alloc()
		_, err := funcCompiler.compileNode(bodyNode, returnReg)
		if err != nil {
			funcCompiler.addError(node.Body, "error compiling arrow function body")
			returnReg = 0
		}
		implicitReturnNeeded = true // Expression body needs implicit return
	default:
		funcCompiler.addError(node.Body, fmt.Sprintf("invalid body type %T for arrow function", node.Body))
		implicitReturnNeeded = false
	}
	if implicitReturnNeeded {
		funcCompiler.emitReturn(returnReg, node.Token.Line)
		funcCompiler.regAlloc.Free(returnReg)
	}

	// Add final implicit return for paths that don't hit explicit returns
	funcCompiler.emitFinalReturn(node.Token.Line)

	// Create function value with custom name
	// Arity: total parameters excluding 'this' (for VM register allocation)
	// Length: params before first default (for ECMAScript function.length property)
	arity := 0
	length := 0
	seenDefault := false
	for _, param := range node.Parameters {
		if param.IsThis {
			continue
		}
		arity++
		if !seenDefault && param.DefaultValue == nil {
			length++
		} else {
			seenDefault = true
		}
	}

	functionChunk := funcCompiler.chunk
	if funcCompiler.hasDirectEval {
		c.captureVisibleForEval(funcCompiler)
	}
	freeSymbols := funcCompiler.freeSymbols
	regSize := funcCompiler.regAlloc.MaxRegs()
	functionChunk.NumSpillSlots = int(funcCompiler.nextSpillSlot) // Set spill slots needed

	// Generate scope descriptor if this arrow function contains direct eval
	if funcCompiler.hasDirectEval {
		functionChunk.ScopeDesc = funcCompiler.generateScopeDescriptor()
		debugPrintf("// [Compiler] Arrow function '%s' has direct eval, generated scope descriptor with %d locals\n",
			nameHint, len(functionChunk.ScopeDesc.LocalNames))
	}

	funcValue := vm.NewFunction(arity, length, len(freeSymbols), int(regSize), node.RestParameter != nil, nameHint, functionChunk, false, node.IsAsync, true, funcCompiler.hasLocalCaptures)
	funcValue.AsFunction().SourceText = c.sourceTextOf(node)
	funcValue.AsFunction().NumRegisterParams = registerParamCount // paserati#467
	constIdx := c.chunk.AddConstant(funcValue)

	// Collect errors from the body compile, as compileArrowFunctionLiteral does.
	if len(funcCompiler.errors) > 0 {
		c.errors = append(c.errors, funcCompiler.errors...)
	}

	return constIdx, freeSymbols, nil
}

// compileArrayLiteralElement compiles one element of an array literal
// (identified by its position in node.Elements) into targetReg. A genuine
// elision - node.Elisions[index] true, e.g. the middle slot of [1,,3] -
// loads the Hole sentinel instead of compiling the UndefinedLiteral
// placeholder Elements holds there, so the resulting array has a real
// sparse hole at that index (paserati#300: HasIndex/hasOwnProperty/`in`/
// Object.keys etc. all already treat a Hole value as an absent own
// property) rather than a present element whose value happens to be
// undefined.
// isContainerLiteral reports whether e is itself an object or array literal -
// the two node types whose compilation recurses through THIS SAME function's
// own register file (a nested function/method literal gets a fresh
// RegisterAllocator via newFunctionCompiler and never competes for registers
// here, however deep its own body is). compileObjectLiteral holds its own
// object reference (hint, and for a computed key, keyReg) live across every
// property's value compile purely to reuse it afterward for that property's
// store - if the value is itself a container literal, that reference sits
// idle-but-allocated for the value's entire, potentially deep/wide recursive
// compile. Gating the spill-around-the-recursive-compile fix on this check
// (mirroring #470's "only when the RHS is itself a chained AssignmentExpression"
// gate) keeps the fix from adding any overhead to the ubiquitous case of a
// literal whose properties/elements are plain values - see paserati#471.
func isContainerLiteral(e parser.Expression) bool {
	switch e.(type) {
	case *parser.ObjectLiteral, *parser.ArrayLiteral:
		return true
	}
	return false
}

func (c *Compiler) compileArrayLiteralElement(node *parser.ArrayLiteral, index int, targetReg Register, line int) (Register, errors.PaseratiError) {
	if index < len(node.Elisions) && node.Elisions[index] {
		c.emitLoadNewConstant(targetReg, vm.Hole, line)
		return targetReg, nil
	}
	return c.compileNode(node.Elements[index], targetReg)
}

func (c *Compiler) compileArrayLiteral(node *parser.ArrayLiteral, hint Register) (Register, errors.PaseratiError) {
	elementCount := len(node.Elements)
	// Normalize elisions (holes) to explicit undefined literals so runtime sees correct length and values.
	// This is now purely a safety net - the parser always fills Elements with
	// an UndefinedLiteral at an elided position (see ArrayLiteral.Elisions) -
	// but keep it in case some other AST construction path still leaves a nil.
	for i, elem := range node.Elements {
		if elem == nil {
			node.Elements[i] = &parser.UndefinedLiteral{Token: parser.GetTokenFromNode(node)}
		}
	}
	if elementCount > 65535 { // Check against total element processing (16-bit limit)
		return BadRegister, NewCompileError(node, "array literal exceeds maximum size of 65535 elements")
	}

	// Track temporary registers for cleanup
	var tempRegs []Register
	defer func() {
		for _, reg := range tempRegs {
			c.regAlloc.Free(reg)
		}
	}()

	// Check if any elements are spread elements
	hasSpread := false
	for _, elem := range node.Elements {
		if _, isSpread := elem.(*parser.SpreadElement); isSpread {
			hasSpread = true
			break
		}
	}

	// If no spread elements, use the original simple implementation
	if !hasSpread {
		return c.compileArrayLiteralSimple(node, hint, tempRegs)
	}

	// Handle array literal with spread elements
	return c.compileArrayLiteralWithSpread(node, hint, tempRegs)
}

// Original implementation for arrays without spread
func (c *Compiler) compileArrayLiteralSimple(node *parser.ArrayLiteral, hint Register, tempRegs []Register) (Register, errors.PaseratiError) {
	elementCount := len(node.Elements)
	line := node.Token.Line

	if elementCount == 0 {
		// Empty array via OpMakeArray
		c.emitOpCode(vm.OpMakeArray, line)
		c.emitByte(byte(hint))
		c.emitByte(0)
		c.emitByte(0)
		return hint, nil
	}

	// `hint` doesn't hold a real value yet at this point: the fast path
	// below only writes into it once every element has already been
	// compiled elsewhere (OpMakeArray, at the very end), and the chunking
	// path's own OpAllocArray hasn't run yet either. Give its register back
	// to the pool for the duration of element/chunk compilation - each of
	// which may itself recurse into an arbitrarily deep/wide nested
	// container literal (paserati#471) and would otherwise have to compete
	// with an idle-but-reserved `hint` for the register file - and reclaim
	// it (preferably the exact same register, via AllocHinted, so the
	// caller-visible register-identity contract holds: whatever function
	// receives our returned register is trusted to have gotten the finished
	// array back in the very register it originally handed us) only once
	// we're actually about to write the array's value into it. Unlike the
	// chunking path and compileObjectLiteral below, this needs no spill
	// slot at all - there's no value here to preserve, only a register
	// number to temporarily lend out.
	originalHint := hint
	c.regAlloc.Free(hint)

	// Dynamic chunking based on available registers, now that hint's own
	// register is back in the pool and counted.
	available := c.regAlloc.AvailableTotal()
	if available < 0 {
		available = 0
	}
	maxChunkByAvail := available / 2
	// Cap chunk size to 32 for good locality.
	// Determine if we should use chunking path (large literal or tight registers)
	useChunking := elementCount > 32 || elementCount > maxChunkByAvail

	if !useChunking {
		// Fast path: try to allocate contiguous block for OpMakeArray
		firstTargetReg, ok := c.regAlloc.TryAllocContiguous(elementCount)
		if ok {
			// Compile elements directly into contiguous positions
			for i := range node.Elements {
				targetReg := firstTargetReg + Register(i)
				if _, err := c.compileArrayLiteralElement(node, i, targetReg, line); err != nil {
					// Free already allocated registers on error
					for j := 0; j < elementCount; j++ {
						c.regAlloc.Free(firstTargetReg + Register(j))
					}
					return BadRegister, err
				}
			}
			// Free the contiguous block BEFORE asking for originalHint back:
			// if originalHint's own register number happens to fall inside
			// this block (quite likely - it was the most-recently-freed
			// register right before TryAllocContiguous ran above, and the
			// free list is consulted last-freed-first), AllocHinted would
			// otherwise see it as still allocated (to this about-to-be-
			// freed block) and needlessly fall back to a substitute -
			// exactly the ordering bug this comment is here to prevent a
			// future edit from reintroducing (paserati#471 post-fix
			// regression: got a substitute here, then treated the move to
			// originalHint as though it fully reconciled the situation
			// without ever telling the allocator originalHint was live
			// again - leaving it dangling in the free list for the very
			// next allocation, e.g. this array's own caller fetching
			// `.join` off of it, to silently clobber). Freeing the block
			// first means the common case reclaims the *exact* register we
			// started with, and OpMakeArray reading from firstTargetReg
			// after the free is safe regardless - freeing only updates
			// compile-time bookkeeping, never the registers' actual runtime
			// contents, and nothing else runs in between to reuse them.
			for i := 0; i < elementCount; i++ {
				c.regAlloc.Free(firstTargetReg + Register(i))
			}
			hint = c.regAlloc.AllocHinted(originalHint)
			c.emitOpCode(vm.OpMakeArray, line)
			c.emitByte(byte(hint))
			c.emitByte(byte(firstTargetReg))
			c.emitByte(byte(elementCount))
			if hint != originalHint {
				c.emitMove(originalHint, hint, line)
				c.regAlloc.Free(hint) // don't leak the substitute AllocHinted fell back to
				hint = originalHint
			}
			return hint, nil
		}
		// Fall back to chunking if we can't get a contiguous block
		// (control flows to the chunking path below, hint remains freed).
	}

	// Large literal path: allocate and copy in chunks to avoid register blowup.
	// This is the first point in this path where `hint` actually needs to
	// hold a real, must-survive value, so reclaim its register now.
	hint = c.regAlloc.AllocHinted(originalHint)

	// 1) Pre-allocate array to full length
	c.emitOpCode(vm.OpAllocArray, line)
	c.emitByte(byte(hint))
	c.emitUint16(uint16(elementCount))

	// hint now holds the real (still-empty) array. Park it in a spill slot
	// between uses instead of leaving it live for the whole chunking loop:
	// it's only actually needed, briefly, once per chunk's own OpArrayCopy
	// call - the rest of the time it would just sit there idle-but-
	// allocated while that chunk's own elements (which may themselves be
	// deeply/widely nested container literals) compile. Unconditional
	// (not gated per-element like compileObjectLiteral below) because
	// chunking is already array-literal compilation's own cold,
	// register-constrained path - entered only for >32 elements or under
	// real register pressure - so the extra store/load pair per chunk is
	// negligible next to the chunk-copy work already happening there, and
	// gating it per element would need the same bookkeeping for no
	// measurable benefit.
	hintSpill := c.AllocSpillSlot()
	c.emitStoreSpill(hintSpill, hint, line)
	c.regAlloc.Free(hint)

	// 2) Emit in chunks
	offset := 0
	for offset < elementCount {
		// Recompute availability for each chunk - hint's register is
		// currently free (parked in hintSpill), so this correctly counts
		// it as available headroom for this chunk's own size choice and
		// for whatever its elements need to compile.
		available = c.regAlloc.AvailableTotal()
		maxChunkByAvail = available / 2
		if maxChunkByAvail < 1 {
			maxChunkByAvail = 1
		}
		remaining := elementCount - offset
		// Hard caps: 32, availability, and maximum contiguous currently possible
		maxContig := c.regAlloc.MaxContiguousAvailable()
		if maxContig < 1 {
			return BadRegister, NewCompileError(node, "array literal: no registers available for chunking")
		}
		n := remaining
		if n > 32 {
			n = 32
		}
		if n > maxChunkByAvail {
			n = maxChunkByAvail
		}
		if n > maxContig {
			n = maxContig
		}
		if n < 1 {
			n = 1
		}

		// Try to allocate a contiguous block for this chunk
		startReg, ok := c.regAlloc.TryAllocContiguous(n)
		if !ok {
			// If contiguous allocation fails, fall back to one-by-one
			// insertion via OpArrayCopy (count=1): a raw slice write into
			// arrObj.elements, same as the chunk-copy path below - unlike
			// OpSetIndex (a full property-set with prototype/setter/proxy
			// semantics meant for real `arr[i] = v` assignments), this can't
			// mishandle a Hole value from an elision (paserati#300).
			for i := 0; i < n; i++ {
				elemReg := c.regAlloc.Alloc()
				if _, err := c.compileArrayLiteralElement(node, offset+i, elemReg, line); err != nil {
					c.regAlloc.Free(elemReg)
					return BadRegister, err
				}
				hint = c.regAlloc.AllocHinted(hint)
				c.emitLoadSpill(hint, hintSpill, line)
				c.emitOpCode(vm.OpArrayCopy, line)
				c.emitByte(byte(hint))
				c.emitUint16(uint16(offset + i))
				c.emitByte(byte(elemReg))
				c.emitByte(1)
				c.regAlloc.Free(elemReg)
				c.emitStoreSpill(hintSpill, hint, line)
				c.regAlloc.Free(hint)
			}
			offset += n
			continue
		}
		// Compile chunk elements into the allocated registers
		for i := 0; i < n; i++ {
			if _, err := c.compileArrayLiteralElement(node, offset+i, startReg+Register(i), line); err != nil {
				// Free already allocated regs before returning
				for j := 0; j <= i; j++ {
					c.regAlloc.Free(startReg + Register(j))
				}
				return BadRegister, err
			}
		}
		// Copy chunk into array at current offset
		hint = c.regAlloc.AllocHinted(hint)
		c.emitLoadSpill(hint, hintSpill, line)
		c.emitOpCode(vm.OpArrayCopy, line)
		c.emitByte(byte(hint))
		c.emitUint16(uint16(offset))
		c.emitByte(byte(startReg))
		c.emitByte(byte(n))
		// Free the temporary registers for this chunk immediately
		for i := 0; i < n; i++ {
			c.regAlloc.Free(startReg + Register(i))
		}
		c.emitStoreSpill(hintSpill, hint, line)
		c.regAlloc.Free(hint)
		offset += n
	}

	// Final reload: bring the finished array back into a live register -
	// preferably the exact one the caller originally gave us.
	hint = c.regAlloc.AllocHinted(originalHint)
	c.emitLoadSpill(hint, hintSpill, line)
	if hint != originalHint {
		c.emitMove(originalHint, hint, line)
		c.regAlloc.Free(hint) // don't leak the substitute AllocHinted fell back to
		hint = originalHint
	}

	return hint, nil
}

// New implementation for arrays with spread elements
// NOTE: tempRegs parameter is kept for API compatibility but no longer used - registers are freed eagerly
func (c *Compiler) compileArrayLiteralWithSpread(node *parser.ArrayLiteral, hint Register, tempRegs []Register) (Register, errors.PaseratiError) {
	line := node.Token.Line

	// Start with an empty array
	c.emitOpCode(vm.OpMakeArray, line)
	c.emitByte(byte(hint)) // DestReg: result array
	c.emitByte(0)          // StartReg: unused for empty array
	c.emitByte(0)          // Count: 0 elements

	// Process each element, adding to the result array
	// Free registers eagerly to avoid exhaustion with large arrays
	for i, elem := range node.Elements {
		if spreadElem, isSpread := elem.(*parser.SpreadElement); isSpread {
			// Compile the spread expression (should be an array)
			spreadReg := c.regAlloc.Alloc()
			_, err := c.compileNode(spreadElem.Argument, spreadReg)
			if err != nil {
				c.regAlloc.Free(spreadReg)
				return BadRegister, err
			}

			// Use OpArraySpread to append all elements from spreadReg to
			// hint - a real spread must read its source through the
			// iterator protocol (which resolves a hole in the SOURCE array
			// to a present Undefined, per spec), so this is deliberately
			// NOT OpArrayAppendRaw.
			c.emitOpCode(vm.OpArraySpread, line)
			c.emitByte(byte(hint))      // DestReg: result array (modified in place)
			c.emitByte(byte(spreadReg)) // SrcReg: array to spread

			// Free spreadReg immediately
			c.regAlloc.Free(spreadReg)

		} else {
			// Regular element (or an elision - see ArrayLiteral.Elisions):
			// compile it (or load the Hole sentinel for an elision) and
			// append the raw register value directly. This used to wrap
			// the element in a synthetic 1-element array and OpArraySpread
			// that in, which - for an elision - would have resolved the
			// Hole to Undefined via OpArraySpread's iterator-based read
			// before it ever reached the destination, silently turning
			// `[1,,...xs,,2]`'s holes into present undefined values
			// (paserati#300 follow-up). OpArrayAppendRaw is a plain slice
			// append (ArrayObject.Append), so a Hole - or any other value -
			// survives unchanged.
			elemReg := c.regAlloc.Alloc()
			_, err := c.compileArrayLiteralElement(node, i, elemReg, line)
			if err != nil {
				c.regAlloc.Free(elemReg)
				return BadRegister, err
			}

			c.emitOpCode(vm.OpArrayAppendRaw, line)
			c.emitByte(byte(hint))    // DestReg: result array (modified in place)
			c.emitByte(byte(elemReg)) // ValueReg: value to append as-is

			c.regAlloc.Free(elemReg)
		}
	}

	// Result array is now in hint register
	return hint, nil
}

func (c *Compiler) compileObjectLiteral(node *parser.ObjectLiteral, hint Register) (Register, errors.PaseratiError) {
	if debugCompiler {
		debugPrintf("Compiling Object Literal (One-by-One): %s\n", node.String())
	}
	line := parser.GetTokenFromNode(node).Line

	// originalHint is the register the caller expects the finished object
	// back in; hint may be locally reassigned below (see the spill/reload
	// around a nested container literal's value compile) whenever the
	// register it started in isn't available again by the time it's next
	// needed - keep it as a defensive fallback so that contract still holds
	// even in that rare case (see the final reconciliation before return).
	originalHint := hint

	// 1. Create an empty object in hint register
	c.emitMakeEmptyObject(hint, line)

	// 2. Set properties one by one
	// NOTE: We free registers eagerly after each property to avoid exhausting
	// registers for objects with many properties (e.g., 1000+ properties in minified code)
	for _, prop := range node.Properties {
		// Check if this is a spread element
		if spreadElement, isSpread := prop.Key.(*parser.SpreadElement); isSpread {
			// Handle spread syntax: {...obj}
			spreadReg := c.regAlloc.Alloc()
			_, err := c.compileNode(spreadElement.Argument, spreadReg)
			if err != nil {
				c.regAlloc.Free(spreadReg)
				return BadRegister, err
			}

			// Use OpObjectSpread to copy all properties from spreadReg to hint
			c.emitOpCode(vm.OpObjectSpread, line)
			c.emitByte(byte(hint))      // DestReg: result object (modified in place)
			c.emitByte(byte(spreadReg)) // SrcReg: object to spread

			// Free spreadReg immediately - we're done with it
			c.regAlloc.Free(spreadReg)
			continue
		}

		// Regular property: compile key and value
		// Track registers to free at end of this property
		var regsToFree []Register
		freePropertyRegs := func() {
			for _, reg := range regsToFree {
				c.regAlloc.Free(reg)
			}
		}

		var keyConstIdx uint16 = 0xFFFF // Invalid index marker
		var isComputedKey bool = false
		var keyReg Register

		switch keyNode := prop.Key.(type) {
		case *parser.Identifier:
			keyStr := keyNode.Value
			keyConstIdx = c.chunk.AddConstant(vm.String(keyStr))
		case *parser.StringLiteral:
			keyStr := keyNode.Value
			keyConstIdx = c.chunk.AddConstant(vm.String(keyStr))
		case *parser.NumberLiteral: // Allow number literal keys, convert to string
			keyStr := keyNode.TokenLiteral()
			keyConstIdx = c.chunk.AddConstant(vm.String(keyStr))
		case *parser.BigIntLiteral: // Allow bigint literal keys, convert to string
			keyStr := keyNode.Value // BigIntLiteral.Value is already string (numeric part without 'n')
			keyConstIdx = c.chunk.AddConstant(vm.String(keyStr))
		case *parser.ComputedPropertyName:
			// Handle computed keys: [expr]
			// Per ECMAScript spec, we must evaluate the key and convert to property key
			// BEFORE evaluating the value expression (important for side effects)
			isComputedKey = true
			keyExprReg := c.regAlloc.Alloc()
			_, err := c.compileNode(keyNode.Expr, keyExprReg)
			if err != nil {
				c.regAlloc.Free(keyExprReg)
				return BadRegister, err
			}
			// Convert to property key immediately (calls toString() if object)
			keyReg = c.regAlloc.Alloc()
			regsToFree = append(regsToFree, keyReg) // keyReg needed until property is set
			c.emitOpCode(vm.OpToPropertyKey, line)
			c.emitByte(byte(keyReg))
			c.emitByte(byte(keyExprReg))
			c.regAlloc.Free(keyExprReg) // keyExprReg no longer needed after ToPropertyKey
		default:
			// Handle other computed expressions directly (like InfixExpression)
			isComputedKey = true
			keyExprReg := c.regAlloc.Alloc()
			_, err := c.compileNode(keyNode, keyExprReg)
			if err != nil {
				c.regAlloc.Free(keyExprReg)
				return BadRegister, err
			}
			// Convert to property key immediately (calls toString() if object)
			keyReg = c.regAlloc.Alloc()
			regsToFree = append(regsToFree, keyReg) // keyReg needed until property is set
			c.emitOpCode(vm.OpToPropertyKey, line)
			c.emitByte(byte(keyReg))
			c.emitByte(byte(keyExprReg))
			c.regAlloc.Free(keyExprReg) // keyExprReg no longer needed after ToPropertyKey
		}

		// Handle MethodDefinition (methods, getters/setters) specially
		if methodDef, isMethodDef := prop.Value.(*parser.MethodDefinition); isMethodDef {
			// Per ECMAScript, we need to set the function name BEFORE compiling
			// Getter names are "get <propName>", setter names are "set <propName>", method names are just "<propName>"
			// Extract property name for static keys to set function name
			if !isComputedKey {
				var propName string
				switch keyNode := prop.Key.(type) {
				case *parser.Identifier:
					propName = keyNode.Value
				case *parser.StringLiteral:
					propName = keyNode.Value
				case *parser.NumberLiteral:
					propName = keyNode.TokenLiteral()
				}
				if propName != "" {
					funcLit := methodDef.Value
					if methodDef.Kind == "getter" {
						funcLit.Name = &parser.Identifier{Token: funcLit.Token, Value: "get " + propName}
					} else if methodDef.Kind == "setter" {
						funcLit.Name = &parser.Identifier{Token: funcLit.Token, Value: "set " + propName}
					} else {
						// Regular method - name is just the property name
						funcLit.Name = &parser.Identifier{Token: funcLit.Token, Value: propName}
					}
				}
			}

			// Compile the function value. Use compileFunctionLiteralAsObjectMethod (not the
			// generic compileNode dispatch) so this method is compiled with isMethod=true -
			// otherwise its synthesized display Name (set above) gets checked as if it were
			// a real named-function-expression binding identifier (#204).
			valueReg := c.regAlloc.Alloc()
			regsToFree = append(regsToFree, valueReg)
			funcConstIndex, freeSymbols, err := c.compileFunctionLiteralAsObjectMethod(methodDef.Value, "")
			if err != nil {
				freePropertyRegs()
				return BadRegister, err
			}
			c.emitClosure(valueReg, funcConstIndex, methodDef.Value, freeSymbols)

			// Handle accessor properties (getters/setters)
			if methodDef.Kind == "getter" || methodDef.Kind == "setter" {
				if isComputedKey {
					// Computed accessor name - use OpDefineAccessorDynamic
					var getterReg, setterReg Register
					if methodDef.Kind == "getter" {
						getterReg = valueReg
						setterReg = c.regAlloc.Alloc()
						regsToFree = append(regsToFree, setterReg)
						c.emitLoadUndefined(setterReg, line)
					} else { // setter
						setterReg = valueReg
						getterReg = c.regAlloc.Alloc()
						regsToFree = append(regsToFree, getterReg)
						c.emitLoadUndefined(getterReg, line)
					}
					c.emitDefineAccessorDynamic(hint, getterReg, setterReg, keyReg, true, line)
					debugPrintf("--- OL MethodDefinition: Defined dynamic %s accessor\n", methodDef.Kind)
					freePropertyRegs()
					continue
				}
			} else if isComputedKey {
				// Computed regular method name in object literal
				// Use OpDefineMethodComputedEnumerable to set [[HomeObject]] and make enumerable
				// (object literal methods are enumerable, and need [[HomeObject]] for super)
				c.emitDefineMethodComputedEnumerable(hint, valueReg, keyReg, line)
				freePropertyRegs()
				continue
			}

			// Get the property name for the getter/setter (static keys only from here)
			var propName string

			// Extract property name from static key
			switch keyNode := prop.Key.(type) {
			case *parser.Identifier:
				propName = keyNode.Value
			case *parser.StringLiteral:
				propName = keyNode.Value
			case *parser.NumberLiteral:
				propName = keyNode.TokenLiteral()
			default:
				freePropertyRegs()
				return BadRegister, NewCompileError(prop.Key, "unsupported key type for getter/setter")
			}

			// Handle accessor properties (getters/setters)
			if methodDef.Kind == "getter" || methodDef.Kind == "setter" {
				// Use OpDefineAccessor for proper ECMAScript accessor properties
				var getterReg, setterReg Register
				if methodDef.Kind == "getter" {
					getterReg = valueReg
					setterReg = c.regAlloc.Alloc()
					regsToFree = append(regsToFree, setterReg)
					c.emitLoadUndefined(setterReg, line)
				} else { // setter
					setterReg = valueReg
					getterReg = c.regAlloc.Alloc()
					regsToFree = append(regsToFree, getterReg)
					c.emitLoadUndefined(getterReg, line)
				}
				nameIdx := c.chunk.AddConstant(vm.String(propName))
				c.emitDefineAccessor(hint, getterReg, setterReg, nameIdx, true, line)
				debugPrintf("--- OL MethodDefinition: Defined %s accessor for '%s'\n", methodDef.Kind, propName)
			} else {
				// Regular method - use OpDefineMethodEnumerable to set [[HomeObject]]
				// Object literal methods are enumerable per ECMAScript spec
				storeNameIdx := c.chunk.AddConstant(vm.String(propName))
				c.emitDefineMethodEnumerable(hint, valueReg, storeNameIdx, line)
				debugPrintf("--- OL MethodDefinition: Defined enumerable method '%s' with [[HomeObject]]\n", propName)
			}
			freePropertyRegs()
		} else {
			// Regular property value
			valueReg := c.regAlloc.Alloc()
			regsToFree = append(regsToFree, valueReg)

			// Per ECMAScript spec, if the value is an anonymous function/class,
			// it should get the property name. This is NamedEvaluation for object properties.
			// Only do this for static (non-computed) keys.
			var valueCompiled bool
			if !isComputedKey {
				var propName string
				switch keyNode := prop.Key.(type) {
				case *parser.Identifier:
					propName = keyNode.Value
				case *parser.StringLiteral:
					propName = keyNode.Value
				case *parser.NumberLiteral:
					propName = keyNode.TokenLiteral()
				}
				// `__proto__: v` sets the prototype (isProtoSetter), so v is not
				// named after the key.
				if propName != "" && propName != "__proto__" {
					// Set function name for anonymous functions
					if arrowFunc, ok := prop.Value.(*parser.ArrowFunctionLiteral); ok {
						// Arrow function - compile with name hint
						funcConstIndex, freeSymbols, compileErr := c.compileArrowFunctionWithName(arrowFunc, propName)
						if compileErr != nil {
							freePropertyRegs()
							return BadRegister, compileErr
						}
						c.emitClosureGeneric(valueReg, funcConstIndex, arrowFunc.Token.Line, &parser.Identifier{Token: arrowFunc.Token, Value: propName}, freeSymbols, true)
						valueCompiled = true
					} else if funcLit, ok := prop.Value.(*parser.FunctionLiteral); ok && (funcLit.Name == nil || funcLit.Name.Value == "") {
						// Anonymous function expression - pass the property key as a name
						// hint so the function's .name is inferred WITHOUT creating a
						// named-function-expression self-binding inside its body. Mutating
						// funcLit.Name here would make `{ sync: function() { sync() } }`
						// resolve `sync` to itself instead of the closed-over outer `sync` (#265).
						funcConstIndex, freeSymbols, compileErr := c.compileFunctionLiteral(funcLit, propName)
						if compileErr != nil {
							freePropertyRegs()
							return BadRegister, compileErr
						}
						c.emitClosure(valueReg, funcConstIndex, funcLit, freeSymbols)
						valueCompiled = true
					} else if classExpr, ok := prop.Value.(*parser.ClassExpression); ok {
						// Inferred name from property - use prefix so no inner binding is created
						if classExpr.Name == nil {
							classExpr.Name = &parser.Identifier{Token: classExpr.Token, Value: "__Inferred__" + propName}
						}
					}
				}
			}

			if !valueCompiled {
				// hint (this object's own reference) - and, for a computed
				// key, keyReg - aren't needed again until this property's
				// own store call just below, but would otherwise sit idle,
				// live, and unusable by anything else for the ENTIRE
				// duration of compiling prop.Value if it's itself a nested
				// object/array literal: that recursive compile shares this
				// same register file (unlike a method/function body, which
				// gets its own), so depth costs one (or two, with a
				// computed key) real registers per level for nothing more
				// than moving a reference back into a register moments
				// later - see paserati#471, the literal-nesting counterpart
				// to #470's chained-assignment fix. Gated narrowly (only
				// when the value is itself a container literal) so a
				// literal whose properties are plain values - the
				// overwhelming common case - pays nothing extra.
				spillHint := isContainerLiteral(prop.Value)
				var hintSpillSlot, keySpillSlot uint16
				var spilledKey bool
				if spillHint {
					hintSpillSlot = c.AllocSpillSlot()
					c.emitStoreSpill(hintSpillSlot, hint, line)
					c.regAlloc.Free(hint)
					if isComputedKey {
						keySpillSlot = c.AllocSpillSlot()
						c.emitStoreSpill(keySpillSlot, keyReg, line)
						c.regAlloc.Free(keyReg)
						spilledKey = true
					}
				}

				_, err := c.compileNode(prop.Value, valueReg)
				if err != nil {
					freePropertyRegs()
					return BadRegister, err
				}

				if spillHint {
					hint = c.regAlloc.AllocHinted(hint)
					c.emitLoadSpill(hint, hintSpillSlot, line)
					if spilledKey {
						oldKeyReg := keyReg
						keyReg = c.regAlloc.AllocHinted(keyReg)
						c.emitLoadSpill(keyReg, keySpillSlot, line)
						if keyReg != oldKeyReg {
							// regsToFree already holds keyReg's old identity
							// (pushed when the key was first computed,
							// above) - repoint it at wherever the reload
							// actually landed so freePropertyRegs() below
							// frees the right register instead of leaking
							// this one and double-freeing (a silent no-op,
							// per the allocator's own guard) the stale one.
							for idx, r := range regsToFree {
								if r == oldKeyReg {
									regsToFree[idx] = keyReg
									break
								}
							}
						}
					}
				}
			}
			debugPrintf("--- OL Value Compiled. valueReg: R%d\n", valueReg)

			// Detect if this is shorthand property syntax ({x} instead of {x: value})
			isShorthand := false
			if keyIdent, keyOk := prop.Key.(*parser.Identifier); keyOk {
				if valIdent, valOk := prop.Value.(*parser.Identifier); valOk {
					// Shorthand if same identifier (by reference) or same name
					isShorthand = (keyIdent == valIdent || keyIdent.Value == valIdent.Value)
				}
			}

			// Check for __proto__ special property (non-computed only)
			// Per Annex B.3.1, only colon syntax sets prototype; shorthand creates own property
			if !isComputedKey && !isShorthand && keyConstIdx != 0xFFFF {
				// Get the property name from constants to check if it's __proto__
				if int(keyConstIdx) < len(c.chunk.Constants) {
					keyVal := c.chunk.Constants[keyConstIdx]
					if keyVal.Type() == vm.TypeString && vm.AsString(keyVal) == "__proto__" {
						// Special handling for __proto__: value sets object's prototype
						c.emitOpCode(vm.OpSetPrototype, line)
						c.emitByte(byte(hint))     // Object register
						c.emitByte(byte(valueReg)) // Prototype value register
						debugPrintf("--- OL: Emitted OpSetPrototype for __proto__: value\n")
						freePropertyRegs()
						continue
					}
				}
			}

			// Set the property based on whether it's computed or static
			if isComputedKey {
				// Check if this is a function/arrow with computed key
				// These need [[HomeObject]] for super property access AND function name setting
				_, isFuncLit := prop.Value.(*parser.FunctionLiteral)
				_, isArrowFunc := prop.Value.(*parser.ArrowFunctionLiteral)
				_, isClassExpr := prop.Value.(*parser.ClassExpression)
				if isFuncLit || isArrowFunc || isClassExpr {
					// Use OpDefineMethodComputedEnumerable to set [[HomeObject]], name, and make enumerable
					c.emitDefineMethodComputedEnumerable(hint, valueReg, keyReg, line)
				} else {
					// Use OpDefineComputedDataProperty for computed keys in object literals.
					// Per ECMAScript, computed properties use CreateDataPropertyOrThrow
					// (i.e., [[DefineOwnProperty]]), NOT [[Set]]. This is critical:
					// { __proto__: proto, ['__proto__']: ownProp } must create an own property
					// for the computed case, not trigger the __proto__ setter.
					c.emitOpCode(vm.OpDefineComputedDataProperty, line)
					c.emitByte(byte(hint))     // Object register
					c.emitByte(byte(valueReg)) // Value register
					c.emitByte(byte(keyReg))   // Key register (computed at runtime)
				}
			} else {
				// Use OpDefineDataProperty for static keys in object literals
				// This uses DefineOwnProperty semantics and can overwrite existing properties
				// including accessors (e.g., { get foo() {}, foo: 1 } - foo becomes data property)
				c.emitDefineDataProperty(hint, valueReg, keyConstIdx, line)
			}
			freePropertyRegs()
		}
	}

	// The object is fully constructed in hint register - reconcile back to
	// the caller's originally-supplied register in case a reload above
	// landed somewhere else (routine, not just a defensive edge case: once
	// a property's own recursive value compile has run, its own freed
	// registers - including whatever this object's hint was relocated out
	// of - are exactly what a *sibling* property's own temp allocations
	// reach for first, so by the time a later reload wants it back it may
	// well be in active use again).
	if hint != originalHint {
		c.emitMove(originalHint, hint, line)
		c.regAlloc.Free(hint) // don't leak the substitute AllocHinted fell back to
		hint = originalHint
	}
	return hint, nil
}

func (c *Compiler) compileTemplateLiteral(node *parser.TemplateLiteral, hint Register) (Register, errors.PaseratiError) {
	line := node.Token.Line
	parts := node.Parts

	// Handle edge case: empty template ``
	if len(parts) == 0 {
		// Empty template becomes empty string
		c.emitLoadNewConstant(hint, vm.String(""), line)
		return hint, nil
	}

	// Handle single part (just a string)
	if len(parts) == 1 {
		if stringPart, ok := parts[0].(*parser.TemplateStringPart); ok {
			c.emitLoadNewConstant(hint, vm.String(stringPart.Value), line)
			return hint, nil
		}
		// Single interpolated expression: convert to string
		_, err := c.compileNode(parts[0], hint)
		if err != nil {
			return BadRegister, err
		}
		// Result is already in hint register, but we might need to convert to string
		// For now, assume expressions evaluate to their string representation
		// TODO: Add explicit string conversion if needed
		return hint, nil
	}

	// Multiple parts: build up result using binary concatenation
	var resultReg Register
	var initialized bool = false

	// Track temporary registers for cleanup
	var tempRegs []Register
	defer func() {
		for _, reg := range tempRegs {
			c.regAlloc.Free(reg)
		}
	}()

	for _, part := range parts {
		switch p := part.(type) {
		case *parser.TemplateStringPart:
			// String part: load as constant
			stringReg := c.regAlloc.Alloc()
			tempRegs = append(tempRegs, stringReg)
			c.emitLoadNewConstant(stringReg, vm.String(p.Value), line)

			if !initialized {
				resultReg = stringReg
				initialized = true
			} else {
				// Concatenate with previous result
				newResultReg := c.regAlloc.Alloc()
				tempRegs = append(tempRegs, newResultReg)
				c.emitStringConcat(newResultReg, resultReg, stringReg, line)
				resultReg = newResultReg
			}

		default:
			// Expression part: compile and concatenate
			exprReg := c.regAlloc.Alloc()
			tempRegs = append(tempRegs, exprReg)
			_, err := c.compileNode(p, exprReg)
			if err != nil {
				return BadRegister, err
			}

			if !initialized {
				resultReg = exprReg
				initialized = true
			} else {
				// Concatenate with previous result
				newResultReg := c.regAlloc.Alloc()
				tempRegs = append(tempRegs, newResultReg)
				c.emitStringConcat(newResultReg, resultReg, exprReg, line)
				resultReg = newResultReg
			}
		}
	}

	// Move final result to hint register if it's different
	if resultReg != hint {
		c.emitMove(hint, resultReg, line)
	}

	return hint, nil
}

// --- Modify signature again to return (uint16, []*Symbol, errors.PaseratiError) ---
func (c *Compiler) compileFunctionLiteral(node *parser.FunctionLiteral, nameHint string) (uint16, []*Symbol, errors.PaseratiError) {
	return c.compileFunctionLiteralWithStrict(node, nameHint, false)
}

// compileFunctionLiteralStrict compiles a function literal that is implicitly strict mode (e.g., class methods)
func (c *Compiler) compileFunctionLiteralStrict(node *parser.FunctionLiteral, nameHint string) (uint16, []*Symbol, errors.PaseratiError) {
	return c.compileFunctionLiteralWithStrict(node, nameHint, true)
}

// compileFunctionLiteralAsMethod compiles a function literal as a method (with [[HomeObject]])
// This is used for class methods and object methods with concise syntax.
// Methods are always strict mode and have a [[HomeObject]] for super property access.
func (c *Compiler) compileFunctionLiteralAsMethod(node *parser.FunctionLiteral, nameHint string) (uint16, []*Symbol, errors.PaseratiError) {
	return c.compileFunctionLiteralWithOptions(node, nameHint, true, true)
}

// compileFunctionLiteralAsObjectMethod compiles a function literal as an object-literal
// method (regular method, getter, or setter). Like class methods it has [[HomeObject]] for
// super property access (isMethod=true), but unlike class methods it is NOT unconditionally
// strict - object literals only become strict if the enclosing scope already is (#204: a
// method's Name is a display name synthesized from its PropertyName for the function's own
// .name property, not a real BindingIdentifier, so isMethod=true also exempts it from the
// eval/arguments/FutureReservedWord binding-identifier checks that only apply to genuine
// named function expressions).
func (c *Compiler) compileFunctionLiteralAsObjectMethod(node *parser.FunctionLiteral, nameHint string) (uint16, []*Symbol, errors.PaseratiError) {
	return c.compileFunctionLiteralWithOptions(node, nameHint, false, true)
}

// compileFunctionLiteralAsFieldInitializer compiles a function literal as a class field initializer.
// Field initializers are strict mode (class bodies are strict) and forbid 'arguments' access in eval.
// This is used when wrapping class field initializer expressions in functions.
func (c *Compiler) compileFunctionLiteralAsFieldInitializer(node *parser.FunctionLiteral, nameHint string) (uint16, []*Symbol, errors.PaseratiError) {
	return c.compileFunctionLiteralWithOptions(node, nameHint, true, false, true)
}

// compileFunctionLiteralWithStrict compiles a function literal with optional forced strict mode
func (c *Compiler) compileFunctionLiteralWithStrict(node *parser.FunctionLiteral, nameHint string, forceStrict bool) (uint16, []*Symbol, errors.PaseratiError) {
	return c.compileFunctionLiteralWithOptions(node, nameHint, forceStrict, false)
}

// compileFunctionLiteralWithOptions compiles a function literal with configurable options
// forceStrict: if true, function is compiled in strict mode (e.g., class methods)
// isMethod: if true, function will have [[HomeObject]] for super property access
// isFieldInitializer: if true, function is a class field initializer (forbids 'arguments' in eval)
func (c *Compiler) compileFunctionLiteralWithOptions(node *parser.FunctionLiteral, nameHint string, forceStrict bool, isMethod bool, isFieldInitializer ...bool) (uint16, []*Symbol, errors.PaseratiError) {
	// 1. Create a new Compiler instance for the function body, linked to the current one
	functionCompiler := newFunctionCompiler(c) // <<< Keep this instance variable

	// 1.4. Mark this as a function body (has implicit 'arguments' binding, unlike module-level or arrow functions)
	functionCompiler.isFunctionBody = true

	// 1.5. Set method compilation flag if this is a method (has [[HomeObject]])
	functionCompiler.isMethodCompilation = isMethod

	// 1.5a. Set class field initializer flag if specified via parameter or AST node.
	// A non-arrow function nested in an initializer has its own 'arguments', so
	// the flag inherited by newFunctionCompiler does not apply to it.
	functionCompiler.isClassFieldInitializer = false
	if len(isFieldInitializer) > 0 && isFieldInitializer[0] {
		functionCompiler.isClassFieldInitializer = true
	}
	// Also check the AST node's IsFieldInitializer flag (set by injectFieldInitializers)
	if node.IsFieldInitializer {
		functionCompiler.isClassFieldInitializer = true
	}

	// 1.5. Set strict mode if forced (e.g., class methods are always strict per ECMAScript spec)
	if forceStrict {
		functionCompiler.chunk.IsStrict = true
		debugPrintf("// [compileFunctionLiteral] Forced strict mode (class method)\n")
	}

	// 1.5b. Check for 'use strict' directive in function body
	if hasStrictDirective(node.Body) {
		functionCompiler.chunk.IsStrict = true
		debugPrintf("// [compileFunctionLiteral] Detected 'use strict' directive in function body\n")
	}

	// 1.6. Strict mode validation: cannot use 'eval' or 'arguments' as function names.
	// This only applies to a genuine named-function-expression binding identifier,
	// not a method's Name - for a method, node.Name is a display name synthesized
	// from its PropertyName (an IdentifierName, which explicitly allows every
	// reserved word) purely so the function's own .name property is correct (#204).
	if functionCompiler.chunk.IsStrict && node.Name != nil && !isMethod {
		if node.Name.Value == "eval" || node.Name.Value == "arguments" {
			functionCompiler.addError(node.Name, fmt.Sprintf("SyntaxError: Function name '%s' is not allowed in strict mode", node.Name.Value))
		}
		// Strict mode validation: FutureReservedWords cannot be used as function names
		if isFutureReservedWord(node.Name.Value) {
			functionCompiler.addError(node.Name, fmt.Sprintf("SyntaxError: Unexpected strict mode reserved word '%s'", node.Name.Value))
		}
	}

	// ... (rest of the function setup: determine name, define inner name, define params) ...
	// --- Determine and set the function name being compiled ---
	var determinedFuncName string
	if nameHint != "" {
		determinedFuncName = nameHint
	} else if node.Name != nil {
		determinedFuncName = node.Name.Value
	} else {
		determinedFuncName = "" // Anonymous functions have empty name (per ECMAScript spec)
	}
	functionCompiler.compilingFuncName = determinedFuncName
	functionCompiler.regAlloc.functionName = determinedFuncName
	// --- End Set Name ---

	// --- Set function context flags ---
	functionCompiler.isAsync = node.IsAsync
	functionCompiler.isGenerator = node.IsGenerator
	// --- End function context ---

	// --- NEW: Handle function name binding for named function expressions ---
	// For named function expressions like: let f = function g() { g(); }
	// The name 'g' should be accessible only inside the function and refer to the function itself
	//
	// We need to distinguish:
	// - Function expression: `let f = function g() {}` - g is inner binding
	// - Function declaration: `function g() {}` - g is outer binding (passed as nameHint)
	//
	// If node.Name matches nameHint, it's a declaration (name already in outer scope)
	// If node.Name differs from nameHint or nameHint is empty, it's a named expression
	var funcNameForInnerBinding string
	var needsInnerNameBinding bool
	// Methods (isMethod=true) never get an inner self-binding: node.Name for a method
	// is a display name synthesized from its PropertyName for the function's own .name
	// property, not a real BindingIdentifier (#204, #389). Only genuine named function
	// expressions create the "the name refers to the function itself inside its body"
	// binding.
	if node.Name != nil && !isMethod {
		// Check if this is a named function expression (not a declaration)
		if nameHint == "" || nameHint != node.Name.Value {
			// This is a named function expression - create inner binding
			funcNameForInnerBinding = node.Name.Value
			needsInnerNameBinding = true
		}
		// If nameHint == node.Name.Value, it's a declaration, no inner binding needed
	}
	// For recursive anonymous functions (let f = function() { f(); }), the name
	// resolves from outer scope naturally, so we don't need special handling
	// --- END NEW ---

	debugPrintf("// [Compiling Function Literal] %s\n", determinedFuncName)

	// 2. Define parameters in the function compiler's *enclosed* scope
	// Track seen parameter names for duplicate detection in strict mode
	seenParams := make(map[string]bool)
	// registerParamCount tracks how many of (named params, then rest param)
	// ended up register-bound, in order - see FunctionObject.NumRegisterParams
	// (paserati#467). Equals the full parameter count unless spilling was
	// needed. Destructuring parameters (step 3.5 below) aren't counted here
	// and remain register-only for now - see that step's own comment.
	registerParamCount := 0

	for _, param := range node.Parameters {
		// Skip 'this' parameters - they don't have names and don't get compiled as regular parameters
		if param.IsThis {
			continue
		}
		// Skip destructuring parameters if parser didn't transform them
		// The desugared declaration statements in the function body will handle binding
		if param.IsDestructuring {
			// Parser should have transformed these, but if not, skip them
			// The destructuring pattern will be handled as statements in the function body
			continue
		}
		// param.Name should never be nil for non-destructuring parameters
		if param.Name == nil {
			// Create a temporary identifier node for error reporting
			tempNode := &parser.Identifier{Token: param.Token, Value: "<parameter>"}
			functionCompiler.addError(tempNode, "parameter has nil Name but IsDestructuring is false")
			continue
		}

		// Strict mode validation: cannot use 'eval' or 'arguments' as parameter names
		if functionCompiler.chunk.IsStrict && (param.Name.Value == "eval" || param.Name.Value == "arguments") {
			functionCompiler.addErrorWithCode(param.Name, errors.TS1100, fmt.Sprintf("Invalid use of '%s' in strict mode.", param.Name.Value))
			// Continue defining it to avoid cascading errors
		}

		// Strict mode validation: FutureReservedWords cannot be used as parameter names
		if functionCompiler.chunk.IsStrict && isFutureReservedWord(param.Name.Value) {
			functionCompiler.addError(param.Name, fmt.Sprintf("SyntaxError: Unexpected strict mode reserved word '%s'", param.Name.Value))
		}

		// Strict mode validation: duplicate parameter names are forbidden
		if functionCompiler.chunk.IsStrict {
			if seenParams[param.Name.Value] {
				functionCompiler.addError(param.Name, fmt.Sprintf("SyntaxError: Duplicate parameter name '%s' not allowed in strict mode", param.Name.Value))
			}
			seenParams[param.Name.Value] = true
		}

		// Bind to a register, or (paserati#467) a spill slot once the
		// register budget reserved for parameters is exhausted.
		_, usedRegister := functionCompiler.defineParamOrSpill(param.Name.Value)
		if usedRegister {
			registerParamCount++
		}
		// Track parameter names for var hoisting (var x; should not reset parameter x)
		functionCompiler.parameterNames[param.Name.Value] = true
		debugPrintf("// [Compiling Function Literal] %s: Parameter %s defined (register=%v)\n", determinedFuncName, param.Name.Value, usedRegister)
	}

	// 2.4. Reserve the rest parameter's register, if present, right here -
	// before ANY default-value/destructuring-parameter compilation gets a
	// chance to allocate and free its own temporary registers (step 3
	// below). The VM does not look up the rest parameter's register by
	// name at call time: it hard-codes the rest array's destination as
	// register index `calleeFunc.Arity` (see call.go's prepareCall,
	// several inlined fast paths in vm.go, and async.go), where Arity is
	// simply the count of named (non-rest) parameters. That is only the
	// correct register number if parameter registers were handed out
	// gaplessly, in order, starting at 0 - true right after this loop
	// (nothing has been freed yet, so the allocator's free list is empty
	// and a fresh Alloc() must return the very next sequential register,
	// i.e. exactly Arity). If the rest parameter's register were allocated
	// later instead (as it used to be, at step 4), a default-parameter
	// temp register freed in between could get recycled into that later
	// Alloc() call, landing the rest parameter one or more registers past
	// where the VM actually writes its array - so reading the rest
	// parameter by name read whatever stale value (or a live temporary)
	// happened to be sitting in the WRONG register, e.g.
	// `function f(n, {step=1}={}, ...rest) { Array.isArray(rest) }` -
	// `{step=1}={}` a plain, non-destructured, default-valued parameter
	// hits this too, no destructuring required - reading false for an
	// array that was actually passed (#443 investigation).
	var restParamReg Register
	var restParamSpillIdx uint16
	var restParamIsSpilled bool
	var restParamPattern parser.Expression // Save pattern for later destructuring
	haveRestParam := node.RestParameter != nil
	if haveRestParam {
		if node.RestParameter.Pattern != nil {
			// A destructured rest parameter (`...[x, y]` / `...{a, b}`) is
			// destructured below (step 4.6) by compileNestedArrayParameter
			// Pattern/compileNestedObjectParameterPattern, which read
			// straight out of restParamReg as a register - they have no
			// spill-slot-aware counterpart yet, so this case stays
			// register-only (paserati#467 leaves it, like other
			// destructuring parameters, as a documented gap: it still fails
			// as a clean register-exhaustion compile error rather than
			// miscompiling).
			restParamReg = functionCompiler.regAlloc.Alloc()
			functionCompiler.regAlloc.Pin(restParamReg)
			registerParamCount++
		} else {
			restParamReg, restParamSpillIdx, restParamIsSpilled = functionCompiler.reserveRestParamSlot()
			if !restParamIsSpilled {
				registerParamCount++
			}
		}
	}

	// 2.5. Handle named function expression binding
	// For named function expressions like: function g() { g(); }
	// The name 'g' should be accessible inside and refer to the closure itself.
	//
	// This MUST happen before default-parameter/destructuring-parameter compilation
	// (steps 3 and 3.5 below), which allocate and free temporary registers for things
	// like the "is this param undefined?" check. If the name binding's register were
	// allocated afterwards (as it used to be), the allocator could hand it the exact
	// register number a temp register had just been freed from - and the VM writes
	// the self-reference into that register number at call setup (see
	// call.go prepareCall), before any bytecode runs. Default-parameter bytecode
	// (which runs at function entry, ahead of the rest of the body) would then
	// clobber the self-reference with its own temporary value before the recursive
	// call ever executed, e.g. `function fact(n, {step=1}={}) { ...; fact(n-1, {step}); }`
	// nested inside another function (#443).
	if needsInnerNameBinding {
		// Per ECMAScript spec: if a parameter has the same name as the function name,
		// the parameter shadows the function name binding. Skip creating the inner
		// binding in this case to avoid overriding the parameter register.
		shadowedByParam := functionCompiler.parameterNames[funcNameForInnerBinding]
		if !shadowedByParam && node.RestParameter != nil && node.RestParameter.Name != nil &&
			node.RestParameter.Name.Value == funcNameForInnerBinding {
			shadowedByParam = true
		}
		if shadowedByParam {
			needsInnerNameBinding = false
		} else {
			// Allocate a register for the function name binding
			nameBindingReg := functionCompiler.regAlloc.Alloc()
			// Use DefineImmutable so assignments to the NFE name are silently ignored in non-strict mode
			functionCompiler.currentSymbolTable.DefineImmutable(funcNameForInnerBinding, nameBindingReg)
			functionCompiler.regAlloc.Pin(nameBindingReg) // Pin since it can be captured

			// No bytecode needs to be emitted here - the VM will initialize this register
			// when the function is called (see call.go prepareCall)
			debugPrintf("// [Compiler] Function name binding '%s' allocated in R%d (will be initialized by VM)\n",
				funcNameForInnerBinding, nameBindingReg)
		}
	}

	// 3. Handle default parameters
	// Build parameter list for TDZ checking (excluding 'this' and destructuring params)
	functionCompiler.parameterList = make([]string, 0, len(node.Parameters))
	for _, param := range node.Parameters {
		if param.IsThis || param.IsDestructuring || param.Name == nil {
			continue
		}
		functionCompiler.parameterList = append(functionCompiler.parameterList, param.Name.Value)
	}

	paramIdx := 0
	for _, param := range node.Parameters {
		// Skip 'this' parameters - they don't have default values and aren't in the symbol table
		if param.IsThis {
			continue
		}
		// Skip destructuring parameters - defaults are handled in the desugared declarations
		if param.IsDestructuring {
			continue
		}
		if param.DefaultValue != nil {
			// param.Name should not be nil here (we checked IsDestructuring above)
			if param.Name == nil {
				tempNode := &parser.Identifier{Token: param.Token, Value: "<parameter>"}
				functionCompiler.addError(tempNode, "non-destructuring parameter has nil Name")
				paramIdx++
				continue
			}
			// Get the parameter's symbol (register- or, paserati#467,
			// spill-slot-bound)
			symbol, _, exists := functionCompiler.currentSymbolTable.Resolve(param.Name.Value)
			if !exists {
				// This should not happen if parameter definition worked correctly
				functionCompiler.addError(param.Name, fmt.Sprintf("parameter %s not found in symbol table", param.Name.Value))
				paramIdx++
				continue
			}
			// Set TDZ tracking: parameters at index >= paramIdx are in TDZ
			functionCompiler.emitParamDefault(symbol, param.DefaultValue, paramIdx, param.Token.Line, param.DefaultValue, param.Name.Value)
		}
		paramIdx++ // Increment for all non-skipped parameters
	}

	// 3.5. Handle destructuring parameters
	// For each destructuring parameter, allocate a register and compile the destructuring code
	// This must happen BEFORE OpInitYield (for generators) so that destructuring errors
	// are thrown during construction, not during the first .next() call
	for i, param := range node.Parameters {
		if debugCompiler {
			fmt.Printf("// [Compiler] Checking param %d: IsThis=%v, IsDestructuring=%v, Pattern=%v\n",
				i, param.IsThis, param.IsDestructuring, param.Pattern != nil)
		}
		if param.IsThis || !param.IsDestructuring || param.Pattern == nil {
			continue
		}

		// Allocate a register for this destructuring parameter (always
		// register-bound, never spilled - see the comment on this loop's
		// declaration-order/positional assumptions; paserati#467 leaves this
		// path as-is).
		// The VM will place the argument value in this register during function call
		paramReg := functionCompiler.regAlloc.Alloc()
		registerParamCount++
		debugPrintf("// [Compiler] Destructuring parameter %d allocated R%d\n", i, paramReg)

		// Handle default value for destructuring parameter
		// If paramReg is undefined, use the default value instead
		if param.DefaultValue != nil {
			// Create a temporary register to hold undefined for comparison
			undefinedReg := functionCompiler.regAlloc.Alloc()
			functionCompiler.emitLoadUndefined(undefinedReg, param.Token.Line)

			// Create another temporary register for the comparison result
			compareReg := functionCompiler.regAlloc.Alloc()
			functionCompiler.emitStrictEqual(compareReg, paramReg, undefinedReg, param.Token.Line)

			// Jump if the comparison is false (parameter is not undefined, so keep original value)
			jumpIfDefinedPos := functionCompiler.emitPlaceholderJump(vm.OpJumpIfFalse, compareReg, param.Token.Line)

			// Free temporary registers
			functionCompiler.regAlloc.Free(undefinedReg)
			functionCompiler.regAlloc.Free(compareReg)

			// Compile the default value expression
			// Calculate TDZ index: count named params before position i
			tdzIndex := 0
			for j := 0; j < i; j++ {
				p := node.Parameters[j]
				if !p.IsThis && !p.IsDestructuring && p.Name != nil {
					tdzIndex++
				}
			}
			defaultValueReg := functionCompiler.regAlloc.Alloc()
			functionCompiler.currentDefaultParamIndex = tdzIndex
			functionCompiler.inDefaultParamScope = true
			_, err := functionCompiler.compileNode(param.DefaultValue, defaultValueReg)
			functionCompiler.inDefaultParamScope = false
			functionCompiler.currentDefaultParamIndex = -1
			if err != nil {
				functionCompiler.addError(param.DefaultValue, fmt.Sprintf("error compiling default value for destructuring parameter: %v", err))
			} else {
				// Move the default value to the parameter register
				if defaultValueReg != paramReg {
					functionCompiler.emitMove(paramReg, defaultValueReg, param.Token.Line)
				}
			}
			functionCompiler.regAlloc.Free(defaultValueReg)

			// Patch the jump to come here (end of default value assignment)
			functionCompiler.patchJump(jumpIfDefinedPos)
		}

		// Compile the destructuring pattern
		// The destructuring will extract values from paramReg and bind them to local variables
		switch pattern := param.Pattern.(type) {
		case *parser.ArrayParameterPattern:
			err := functionCompiler.compileNestedArrayParameterPattern(pattern, paramReg, false, false, param.Token.Line)
			if err != nil {
				functionCompiler.addError(param, fmt.Sprintf("error compiling parameter destructuring: %v", err))
			}
		case *parser.ObjectParameterPattern:
			err := functionCompiler.compileNestedObjectParameterPattern(pattern, paramReg, false, false, param.Token.Line)
			if err != nil {
				functionCompiler.addError(param, fmt.Sprintf("error compiling parameter destructuring: %v", err))
			}
		default:
			functionCompiler.addError(param, "unsupported parameter pattern type")
		}
	}

	// 4. Handle rest parameter (if present)
	// The register itself was already reserved at step 2.4, before default-
	// value/destructuring temp registers could get in its way - here we
	// just bind the name (or stash the pattern for step 4.6).
	if haveRestParam {
		// Check if it's a simple identifier or destructuring pattern
		if node.RestParameter.Name != nil {
			// Simple rest parameter like ...args
			if restParamIsSpilled {
				functionCompiler.currentSymbolTable.DefineSpilled(node.RestParameter.Name.Value, restParamSpillIdx)
				debugPrintf("// [Compiler] Rest parameter '%s' defined in spill slot %d\n", node.RestParameter.Name.Value, restParamSpillIdx)
			} else {
				functionCompiler.currentSymbolTable.Define(node.RestParameter.Name.Value, restParamReg)
				debugPrintf("// [Compiler] Rest parameter '%s' defined in R%d\n", node.RestParameter.Name.Value, restParamReg)
			}
			// Track rest parameter name for var hoisting
			functionCompiler.parameterNames[node.RestParameter.Name.Value] = true
		} else if node.RestParameter.Pattern != nil {
			// Destructuring rest parameter like ...[x, y] or ...{a, b}
			// Save the pattern for generating destructuring code after function prologue
			restParamPattern = node.RestParameter.Pattern
			debugPrintf("// [Compiler] Rest parameter with destructuring pattern in R%d\n", restParamReg)
		}
	}

	// 4.6. Generate destructuring code for rest parameter pattern (if needed)
	// This must happen BEFORE compiling the function body so the destructured variables are available
	if restParamPattern != nil {
		// Generate destructuring code based on pattern type
		switch pattern := restParamPattern.(type) {
		case *parser.ArrayParameterPattern:
			// Convert to destructuring and compile it
			err := functionCompiler.compileNestedArrayParameterPattern(pattern, restParamReg, false, false, node.Token.Line)
			if err != nil {
				functionCompiler.addError(node.RestParameter, fmt.Sprintf("error compiling rest parameter destructuring: %v", err))
			}
		case *parser.ObjectParameterPattern:
			// Convert to destructuring and compile it
			err := functionCompiler.compileNestedObjectParameterPattern(pattern, restParamReg, false, false, node.Token.Line)
			if err != nil {
				functionCompiler.addError(node.RestParameter, fmt.Sprintf("error compiling rest parameter destructuring: %v", err))
			}
		default:
			functionCompiler.addError(node.RestParameter, "unsupported rest parameter pattern type")
		}
	}

	functionCompiler.setupEvalEnv(node.Body, node.Token.Line)

	// 4.5. For generators, emit OpInitYield AFTER compiling desugared parameter declarations
	// The parser desugars destructuring parameters into const declarations at the start of the body
	// We need to compile those first, then emit OpInitYield, then compile the rest of the body
	if node.IsGenerator {
		debugPrintf("// [Generator] Compiling with OpInitYield after desugared parameters\n")

		// Compile the body specially for generators to insert OpInitYield at the right place
		bodyReg := functionCompiler.regAlloc.Alloc()
		// Note: deliberately NOT setting isCompilingFunctionBody=true here. That flag
		// tells the *next* BlockStatement compileNode call "you are the function's own
		// top-level body, don't create an enclosed scope for yourself" - it's consumed
		// (and cleared) by the very first BlockStatement dispatch it sees. A generator's
		// top-level body is never itself passed through compileNode (its statements are
		// walked by hand below, to splice in OpInitYield at the right place), so setting
		// this flag true here doesn't do anything at that level - it just survives to be
		// wrongly consumed by the first NESTED block statement instead (e.g. an `if`'s
		// consequence), telling it to skip creating its own enclosed scope. That made a
		// block-scoped `let`/`const` inside the first nested block get predefined
		// directly into the generator's own top-level symbol table (and never freed on
		// block exit) rather than a scoped child table - leaking past the block and
		// shadowing/clobbering any enclosing binding of the same name (#271).

		// Get the body as a block statement (it's always a BlockStatement for function literals)
		blockBody := node.Body
		if blockBody != nil {
			// Compile desugared parameter declarations first (they're at the start of the block)
			// The parser transforms destructuring parameters into regular parameters named __destructured_param_N
			// and adds ArrayDestructuringDeclaration or ObjectDestructuringDeclaration statements at the start of the body
			// We need to compile these BEFORE OpInitYield so errors throw during construction
			desugarCount := 0
			for i, stmt := range blockBody.Statements {
				if debugCompiler {
					fmt.Printf("// [Generator] Checking statement %d: type=%T\n", i, stmt)
				}
				// Check if this is a desugared parameter declaration
				isDesugared := false

				if arrayDecl, ok := stmt.(*parser.ArrayDestructuringDeclaration); ok {
					// Check if the value is an identifier matching __destructured_param_*
					if ident, ok := arrayDecl.Value.(*parser.Identifier); ok {
						if len(ident.Value) >= 21 && ident.Value[:21] == "__destructured_param_" {
							isDesugared = true
						}
					}
				} else if objDecl, ok := stmt.(*parser.ObjectDestructuringDeclaration); ok {
					// Check if the value is an identifier matching __destructured_param_*
					if ident, ok := objDecl.Value.(*parser.Identifier); ok {
						if debugCompiler {
							fmt.Printf("// [Generator]   ObjectDestructuringDeclaration.Value = %s\n", ident.Value)
						}
						if len(ident.Value) >= 21 && ident.Value[:21] == "__destructured_param_" {
							isDesugared = true
						}
					} else if debugCompiler {
						fmt.Printf("// [Generator]   ObjectDestructuringDeclaration.Value is not Identifier: %T\n", objDecl.Value)
					}
				}

				if !isDesugared {
					break // Stop when we hit a non-desugared statement
				}

				// Compile this desugared parameter declaration. A compile
				// error here must not be discarded - see the identical
				// handling on the non-generator body path below (the
				// carve-out that used to live here, for the `yield *\n expr`
				// parser bug, was removed once that bug was fixed - #464).
				stmtReg := functionCompiler.regAlloc.Alloc()
				if _, err := functionCompiler.compileNode(stmt, stmtReg); err != nil {
					functionCompiler.errors = append(functionCompiler.errors, err)
				}
				functionCompiler.regAlloc.Free(stmtReg)
				desugarCount++

				debugPrintf("// [Generator] Compiled desugared parameter declaration %d\n", i)
			}

			// Hoist var declarations from remaining statements BEFORE OpInitYield
			// This ensures variables are defined in the symbol table for identifier resolution
			remainingStmts := blockBody.Statements[desugarCount:]
			varNames := collectVarDeclarations(remainingStmts)
			for _, name := range varNames {
				// Skip if already defined in CURRENT scope (e.g., by a parameter)
				// Don't use Resolve() here - it traverses parent scopes and would skip
				// local vars that shadow globals. We only want to skip actual duplicates
				// in the current function scope (like a parameter with the same name).
				if _, alreadyInCurrentScope := functionCompiler.currentSymbolTable.store[name]; alreadyInCurrentScope {
					continue
				}
				// Allocate register and define the variable, initialize to undefined
				reg, ok := functionCompiler.regAlloc.TryAllocForVariable()
				if ok {
					functionCompiler.currentSymbolTable.Define(name, reg)
					// Initialize the register to undefined (hoisted vars start as undefined)
					functionCompiler.emitLoadUndefined(reg, node.Token.Line)
					debugPrintf("// [Generator VarHoist] Hoisted var '%s' in R%d (initialized to undefined)\n", name, reg)
				} else {
					// Variable threshold reached, use spilling
					spillIdx := functionCompiler.AllocSpillSlot()
					functionCompiler.currentSymbolTable.DefineSpilled(name, spillIdx)
					// Initialize spill slot to undefined
					tempReg := functionCompiler.regAlloc.Alloc()
					functionCompiler.emitLoadUndefined(tempReg, node.Token.Line)
					functionCompiler.emitStoreSpill(spillIdx, tempReg, node.Token.Line)
					functionCompiler.regAlloc.Free(tempReg)
					debugPrintf("// [Generator VarHoist] Hoisted var '%s' in SPILL SLOT %d (initialized to undefined)\n", name, spillIdx)
				}
			}

			// Predefine top-level let/const bindings from remaining statements BEFORE
			// OpInitYield too (#262). Regular (non-generator) function bodies get this
			// via the general BlockStatement "pass 0" predefine step in compileNode,
			// but a generator's body is compiled statement-by-statement here instead
			// (to splice in OpInitYield at the right point), which skipped that pass
			// entirely for let/const. Left unhandled, a body-local `const`/`let` had no
			// entry in the generator's own symbol table until its declaration statement
			// was compiled - so an *enclosing function's* same-named parameter or outer
			// binding was found instead by the Resolve() calls compileConstStatement/
			// compileLetStatement use to detect an already-predefined binding, and the
			// body-local declaration silently wrote into (what it thought was) that
			// existing register instead of ever defining its own local, leaving every
			// read of the name resolve as a captured upvalue of the outer binding.
			for _, stmt := range remainingStmts {
				switch s := stmt.(type) {
				case *parser.LetStatement:
					for _, name := range parser.DeclaredNames(s) {
						functionCompiler.predefineLexicalName(name, false, s.Token.Line)
					}
				case *parser.ConstStatement:
					for _, name := range parser.DeclaredNames(s) {
						functionCompiler.predefineLexicalName(name, true, s.Token.Line)
					}
				case *parser.ObjectDestructuringDeclaration:
					if s.Token.Literal == "let" || s.Token.Literal == "const" {
						for _, name := range extractDestructuringVarNames(s) {
							functionCompiler.predefineLexicalName(name, s.Token.Literal == "const", s.Token.Line)
						}
					}
				case *parser.ArrayDestructuringDeclaration:
					if s.Token.Literal == "let" || s.Token.Literal == "const" {
						for _, name := range extractArrayDestructuringVarNames(s) {
							functionCompiler.predefineLexicalName(name, s.Token.Literal == "const", s.Token.Line)
						}
					}
				}
			}

			// Function declarations are instantiated before the generator
			// starts, with every sibling bound first, as the BlockStatement
			// path does for an ordinary body. Compiling them one statement at a
			// time instead left a forward reference to a later sibling
			// resolving as a global (#755).
			if len(blockBody.HoistedDeclarations) > 0 {
				spillTemp := functionCompiler.regAlloc.Alloc()
				if _, err := functionCompiler.emitHoistedFunctionDeclarations(blockBody.HoistedDeclarations, spillTemp); err != nil {
					functionCompiler.errors = append(functionCompiler.errors, err)
				}
				functionCompiler.regAlloc.Free(spillTemp)
			}

			// NOW emit OpInitYield after desugared parameters and var hoisting
			functionCompiler.emitOpCode(vm.OpInitYield, node.Body.Token.Line)
			debugPrintf("// [Generator] Emitted OpInitYield after %d desugared parameter declarations\n", desugarCount)

			// Compile remaining statements (the actual body). See the
			// identical error handling on the desugared-parameter loop above.
			for i := desugarCount; i < len(blockBody.Statements); i++ {
				stmtReg := functionCompiler.regAlloc.Alloc()
				if _, err := functionCompiler.compileNode(blockBody.Statements[i], stmtReg); err != nil {
					functionCompiler.errors = append(functionCompiler.errors, err)
				}
				functionCompiler.regAlloc.Free(stmtReg)
			}
		} else {
			// Non-block body (arrow function expression) - just emit OpInitYield first
			functionCompiler.emitOpCode(vm.OpInitYield, node.Body.Token.Line)
			if _, err := functionCompiler.compileNode(node.Body, bodyReg); err != nil {
				functionCompiler.errors = append(functionCompiler.errors, err)
			}
		}

		// Defensive reset only - this branch never sets isCompilingFunctionBody true
		// (see the comment above), so this is normally a no-op. Left in case some
		// nested compileNode call above ever sets it and fails to clear it itself.
		functionCompiler.isCompilingFunctionBody = false
		functionCompiler.regAlloc.Free(bodyReg)
	} else {
		// Non-generator: compile body normally
		bodyReg := functionCompiler.regAlloc.Alloc()
		functionCompiler.isCompilingFunctionBody = true
		if _, err := functionCompiler.compileNode(node.Body, bodyReg); err != nil {
			// A compile error from the function body must not be discarded:
			// this used to be a bare `_, _ =`, which let a statement that
			// failed to compile (e.g. an array literal over the 65535-
			// element limit, or any other compileNode error) silently
			// produce truncated/wrong bytecode for the whole function -
			// no error reported, process exits 0 - instead of failing the
			// compile the way the identical construct at the top level of
			// a script already correctly does. See the "Collect any
			// additional errors from the sub-compilation" merge below,
			// which only ever picked up errors added via functionCompiler's
			// own addError/addErrorWithCode side-channel - never one
			// returned directly from compileNode and dropped here.
			functionCompiler.errors = append(functionCompiler.errors, err)
		}
		functionCompiler.isCompilingFunctionBody = false
		functionCompiler.regAlloc.Free(bodyReg)
	}

	// 6. Finalize function chunk (add implicit return to the function's chunk)
	functionCompiler.emitFinalReturn(node.Body.Token.Line) // Use body's end token? Or func literal token?
	functionChunk := functionCompiler.chunk

	// <<< ADDED: Debug dump function bytecode >>>
	if debugCompiler {
		fmt.Printf("\n=== Function Bytecode: %s ===\n", determinedFuncName)
		fmt.Print(functionChunk.DisassembleChunk(determinedFuncName))
		fmt.Printf("=== END %s ===\n\n", determinedFuncName)
	}
	// <<< END ADDED >>>

	// <<< Get freeSymbols from the functionCompiler instance >>>
	if functionCompiler.hasDirectEval {
		c.captureVisibleForEval(functionCompiler)
	}
	freeSymbols := functionCompiler.freeSymbols
	// Collect any additional errors from the sub-compilation
	if len(functionCompiler.errors) > 0 {
		c.errors = append(c.errors, functionCompiler.errors...)
	}
	regSize := functionCompiler.regAlloc.MaxRegs()
	functionChunk.NumSpillSlots = int(functionCompiler.nextSpillSlot) // Set spill slots needed

	// Generate scope descriptor if this function contains direct eval
	if functionCompiler.hasDirectEval {
		functionChunk.ScopeDesc = functionCompiler.generateScopeDescriptor()
		debugPrintf("// [Compiler] Function '%s' has direct eval, generated scope descriptor with %d locals\n",
			determinedFuncName, len(functionChunk.ScopeDesc.LocalNames))
	}

	// 7. Create the bytecode.Function object
	// Determine funcName per ECMAScript spec:
	// - Named functions keep their own name (e.g., function x() {} has name "x")
	// - Anonymous functions inherit name from binding context (e.g., var f = function() {} has name "f")
	var funcName string
	if node.Name != nil {
		// Named function - always use the function's own name
		funcName = node.Name.Value
	} else if nameHint != "" {
		// Anonymous function - use the binding context name (name inference)
		funcName = nameHint
	} else {
		funcName = "" // Anonymous functions have empty name (per ECMAScript spec)
	}

	// DEBUG: Print RegisterSize for all functions
	if debugRegAlloc {
		fmt.Printf("[REGSIZE] Function '%s' (gen=%v) has RegisterSize=%d (maxReg=%d)\n", funcName, node.IsGenerator, regSize, functionCompiler.regAlloc.maxReg)
	}

	// DEBUG: Disassemble generator functions
	if debugCompiledCode && node.IsGenerator {
		fmt.Printf("\n=== GENERATOR BYTECODE: %s ===\n", funcName)
		fmt.Print(functionChunk.DisassembleChunk(funcName))
		fmt.Printf("=== END GENERATOR ===\n\n")
	}

	// 8. Add the function object to the *outer* compiler's constant pool.
	// Arity: total parameters excluding 'this' (for VM register allocation)
	// Length: params before first default (for ECMAScript function.length property)
	arity := 0
	length := 0
	seenDefault := false
	hasSimpleParams := node.RestParameter == nil
	for _, param := range node.Parameters {
		if param.IsThis {
			continue
		}
		arity++
		if param.IsDestructuring || param.DefaultValue != nil ||
			(param.Name != nil && strings.HasPrefix(param.Name.Value, "__destructured_param_")) {
			hasSimpleParams = false
		}
		if !seenDefault && param.DefaultValue == nil {
			length++
		} else {
			seenDefault = true
		}
	}
	functionChunk.HasSimpleParameterList = hasSimpleParams
	funcValue := vm.NewFunction(arity, length, len(freeSymbols), int(regSize), node.RestParameter != nil, funcName, functionChunk, node.IsGenerator, node.IsAsync, false, functionCompiler.hasLocalCaptures) // isArrowFunction = false for regular functions
	// MethodDefinition functions (object/class methods, accessors) have no
	// [[Construct]] and no own "prototype".
	funcValue.AsFunction().IsMethod = isMethod
	funcValue.AsFunction().SourceText = c.sourceTextOf(node)
	funcValue.AsFunction().NumRegisterParams = registerParamCount                                                                                                                                          // paserati#467

	// Set the name binding register if this is a named function expression
	if needsInnerNameBinding {
		// Find the register we allocated for the name binding
		if symbol, _, found := functionCompiler.currentSymbolTable.Resolve(funcNameForInnerBinding); found {
			funcObj := funcValue.AsFunction()
			funcObj.NameBindingRegister = int(symbol.Register)
			debugPrintf("// [Compiler] Function '%s' has name binding in R%d\n", funcName, symbol.Register)
		}
	}

	constIdx := c.chunk.AddConstant(funcValue)

	// <<< REMOVE OpClosure EMISSION FROM HERE (should already be removed) >>>

	// --- Return the constant index, the free symbols, and nil error ---
	// Accumulated errors are in c.errors.
	return constIdx, freeSymbols, nil // <<< MODIFY return statement
}

// hasStrictDirective checks if a block statement begins with a directive prologue containing 'use strict'.
// Per ECMAScript spec, a directive prologue is the longest sequence of ExpressionStatements
// at the start of a function body where each is a string literal. Any "use strict" in this
// sequence enables strict mode.
func hasStrictDirective(body *parser.BlockStatement) bool {
	if body == nil || len(body.Statements) == 0 {
		return false
	}

	// Iterate through the directive prologue (consecutive string literal ExpressionStatements)
	for _, stmt := range body.Statements {
		exprStmt, ok := stmt.(*parser.ExpressionStatement)
		if !ok {
			// Not an ExpressionStatement - directive prologue ends
			break
		}
		strLit, ok := exprStmt.Expression.(*parser.StringLiteral)
		if !ok {
			// ExpressionStatement but not a string literal - directive prologue ends
			break
		}
		// This is a directive - check if it's "use strict". Directive Prologue
		// matching is on raw source text, so a literal containing an escape
		// sequence or line continuation (e.g. 'use str\ict') must not count.
		if strLit.Value == "use strict" && !strLit.HasEscape {
			return true
		}
		// Otherwise it's another directive (like "another directive"), continue checking
	}

	return false
}
