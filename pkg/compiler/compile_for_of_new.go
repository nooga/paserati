package compiler

import (
	"github.com/nooga/paserati/pkg/errors"
	"github.com/nooga/paserati/pkg/lexer"
	"github.com/nooga/paserati/pkg/parser"
	"github.com/nooga/paserati/pkg/vm"
)

// compileForOfStatementLabeled compiles for-of loops using iterator protocol uniformly
func (c *Compiler) compileForOfStatementLabeled(node *parser.ForOfStatement, label string, hint Register) (Register, errors.PaseratiError) {
	defer c.pushLexicalScope(lexicalDeclNames([]parser.Statement{node.Variable}))()
	// Track temporary registers for cleanup
	var tempRegs []Register
	defer func() {
		for _, reg := range tempRegs {
			c.regAlloc.Free(reg)
		}
	}()

	// Check if this is a lexical binding (let/const) that needs its own scope
	// This ensures loop variables shadow outer variables with the same name
	var hasLexicalDecl bool
	var prevSymbolTable *SymbolTable
	switch v := node.Variable.(type) {
	case *parser.LetStatement, *parser.ConstStatement:
		hasLexicalDecl = true
	case *parser.ArrayDestructuringDeclaration:
		hasLexicalDecl = v.Token.Type == lexer.LET || v.Token.Type == lexer.CONST
	case *parser.ObjectDestructuringDeclaration:
		hasLexicalDecl = v.Token.Type == lexer.LET || v.Token.Type == lexer.CONST
	}
	if hasLexicalDecl {
		prevSymbolTable = c.currentSymbolTable
		c.currentSymbolTable = NewEnclosedSymbolTable(c.currentSymbolTable)

		// Define TDZ bindings for let/const variables BEFORE compiling iterable expression
		// This ensures closures captured in the iterable expression see the TDZ state
		// We must also emit OpLoadUninitialized to mark the register as TDZ
		switch v := node.Variable.(type) {
		case *parser.LetStatement:
			reg := c.regAlloc.Alloc()
			c.currentSymbolTable.DefineTDZ(v.Name.Value, reg)
			c.trackLocalName(v.Name.Value, reg)
			c.emitLoadUninitialized(reg, node.Token.Line)
		case *parser.ConstStatement:
			reg := c.regAlloc.Alloc()
			c.currentSymbolTable.DefineConstTDZ(v.Name.Value, reg)
			c.trackLocalName(v.Name.Value, reg)
			c.emitLoadUninitialized(reg, node.Token.Line)
		case *parser.ArrayDestructuringDeclaration:
			for _, elem := range v.Elements {
				if elem.Target == nil {
					continue
				}
				if ident, ok := elem.Target.(*parser.Identifier); ok {
					reg := c.regAlloc.Alloc()
					if v.IsConst {
						c.currentSymbolTable.DefineConstTDZ(ident.Value, reg)
					} else {
						c.currentSymbolTable.DefineTDZ(ident.Value, reg)
					}
					c.trackLocalName(ident.Value, reg)
					c.emitLoadUninitialized(reg, node.Token.Line)
				}
			}
		case *parser.ObjectDestructuringDeclaration:
			for _, prop := range v.Properties {
				if prop.Target == nil {
					continue
				}
				if ident, ok := prop.Target.(*parser.Identifier); ok {
					reg := c.regAlloc.Alloc()
					if v.IsConst {
						c.currentSymbolTable.DefineConstTDZ(ident.Value, reg)
					} else {
						c.currentSymbolTable.DefineTDZ(ident.Value, reg)
					}
					c.trackLocalName(ident.Value, reg)
					c.emitLoadUninitialized(reg, node.Token.Line)
				}
			}
		}
	}
	// Ensure we restore the scope when done
	defer func() {
		if prevSymbolTable != nil {
			c.currentSymbolTable = prevSymbolTable
		}
	}()

	// 1. Compile the iterable expression
	iterableReg := c.regAlloc.Alloc()
	tempRegs = append(tempRegs, iterableReg)
	_, err := c.compileNode(node.Iterable, iterableReg)
	if err != nil {
		return BadRegister, err
	}

	iteratorObjReg := c.regAlloc.Alloc()
	tempRegs = append(tempRegs, iteratorObjReg)
	if node.IsAsync {
		// GetIterator(iterable, async), with the async-from-sync fallback
		c.emitGetAsyncIterator(iterableReg, iteratorObjReg, node.Token.Line)
	} else {
		// 2. Get Symbol.iterator from global Symbol
		symbolObjReg := c.regAlloc.Alloc()
		tempRegs = append(tempRegs, symbolObjReg)
		symIdx := c.GetOrAssignGlobalIndex("Symbol")
		c.emitGetGlobal(symbolObjReg, symIdx, node.Token.Line)

		// 3. Get Symbol.iterator property
		propNameReg := c.regAlloc.Alloc()
		tempRegs = append(tempRegs, propNameReg)
		c.emitLoadNewConstant(propNameReg, vm.String("iterator"), node.Token.Line)

		iteratorKeyReg := c.regAlloc.Alloc()
		tempRegs = append(tempRegs, iteratorKeyReg)
		c.emitOpCode(vm.OpGetIndex, node.Token.Line)
		c.emitByte(byte(iteratorKeyReg))
		c.emitByte(byte(symbolObjReg))
		c.emitByte(byte(propNameReg))

		// 4. Get iterable[Symbol.iterator]
		iteratorMethodReg := c.regAlloc.Alloc()
		tempRegs = append(tempRegs, iteratorMethodReg)
		c.emitOpCode(vm.OpGetIndex, node.Token.Line)
		c.emitByte(byte(iteratorMethodReg))
		c.emitByte(byte(iterableReg))
		c.emitByte(byte(iteratorKeyReg))

		// 5. Call the iterator method to get iterator object
		c.emitCallMethod(iteratorObjReg, iteratorMethodReg, iterableReg, 0, node.Token.Line)

		// 5a. Validate that the iterator object is actually an object (not null/undefined/primitive)
		// ECMAScript spec requires iterator to be an object
		c.emitOpCode(vm.OpTypeGuardIteratorReturn, node.Token.Line)
		c.emitByte(byte(iteratorObjReg))
	}

	// 6. Get iterator.next method (once, outside loop)
	nextMethodReg := c.regAlloc.Alloc()
	tempRegs = append(tempRegs, nextMethodReg)
	nextConstIdx := c.chunk.AddConstant(vm.String("next"))
	c.emitGetProp(nextMethodReg, iteratorObjReg, nextConstIdx, node.Token.Line)

	// 6a. Fast-path probe (sync loops only): if the cached next method is the
	// built-in array iterator's, each iteration can step the array directly
	// (OpFastIterNext) with no call and no {value, done} allocation. Checked
	// once per loop - next is cached in a register above, matching the spec's
	// IteratorRecord.[[NextMethod]], so a mid-loop replacement of next is
	// unobservable on the generic path too.
	fastFlagReg := BadRegister
	if !node.IsAsync {
		fastFlagReg = c.regAlloc.Alloc()
		tempRegs = append(tempRegs, fastFlagReg)
		c.emitOpCode(vm.OpIterFastCheck, node.Token.Line)
		c.emitByte(byte(fastFlagReg))
		c.emitByte(byte(iteratorObjReg))
		c.emitByte(byte(nextMethodReg))
	}

	// Per ECMAScript spec, initialize completion value V = undefined
	c.emitLoadUndefined(hint, node.Token.Line)

	// 7. Loop start & context setup
	loopStartPos := len(c.chunk.Code)
	loopContext := &LoopContext{
		Label:                      label,
		LoopStartPos:               loopStartPos,
		BreakPlaceholderPosList:    make([]int, 0),
		ContinuePlaceholderPosList: make([]int, 0),
		IteratorCleanup: &IteratorCleanupInfo{
			IteratorReg:          iteratorObjReg,
			UsesIteratorProtocol: true,
			IsAsync:              node.IsAsync,
		},
		CompletionReg: hint, // For break/continue to update via UpdateEmpty
	}
	c.loopContextStack = append(c.loopContextStack, loopContext)
	loopContext.WithDepth, loopContext.WithCount = c.currentFuncWithDepth, c.currentFuncWithCount

	// 8. Produce {value, done} for this iteration. The fast path steps the
	// array iterator in place (no call, no result object); the generic path
	// calls next() and reads .done/.value exactly as before. Both paths
	// converge with doneReg and valueReg populated. Registers are allocated
	// up front so the two emission paths share them.
	resultReg := c.regAlloc.Alloc()
	tempRegs = append(tempRegs, resultReg)
	doneReg := c.regAlloc.Alloc()
	tempRegs = append(tempRegs, doneReg)
	notDoneReg := c.regAlloc.Alloc()
	tempRegs = append(tempRegs, notDoneReg)
	valueReg := c.regAlloc.Alloc()
	tempRegs = append(tempRegs, valueReg)

	fastExitJump := -1
	fastToBodyJump := -1
	if fastFlagReg != BadRegister {
		toGenericJump := c.emitPlaceholderJump(vm.OpJumpIfFalse, fastFlagReg, node.Token.Line)
		c.emitOpCode(vm.OpFastIterNext, node.Token.Line)
		c.emitByte(byte(valueReg))
		c.emitByte(byte(doneReg))
		c.emitByte(byte(iteratorObjReg))
		c.emitByte(byte(nextMethodReg))
		c.emitOpCode(vm.OpNot, node.Token.Line)
		c.emitByte(byte(notDoneReg))
		c.emitByte(byte(doneReg))
		fastExitJump = c.emitPlaceholderJump(vm.OpJumpIfFalse, notDoneReg, node.Token.Line)
		fastToBodyJump = c.emitPlaceholderJump(vm.OpJump, 0, node.Token.Line)
		c.patchJump(toGenericJump) // generic next-step starts here
	}

	// Generic path: call iterator.next() to get {value, done} (or
	// Promise<{value, done}> for async)
	c.emitCallMethod(resultReg, nextMethodReg, iteratorObjReg, 0, node.Token.Line)

	// 8a. For async iterators, await the promise
	if node.IsAsync {
		awaitedReg := c.regAlloc.Alloc()
		tempRegs = append(tempRegs, awaitedReg)
		c.emitOpCode(vm.OpAwait, node.Token.Line)
		c.emitByte(byte(awaitedReg))
		c.emitByte(byte(resultReg))
		resultReg = awaitedReg // Use awaited result
	}

	// 8b. Validate that iterator result is an object (required by ECMAScript spec)
	// If not an object, throw TypeError
	c.emitOpCode(vm.OpTypeGuardIteratorReturn, node.Token.Line)
	c.emitByte(byte(resultReg))

	// 9. Get result.done
	doneConstIdx := c.chunk.AddConstant(vm.String("done"))
	c.emitGetProp(doneReg, resultReg, doneConstIdx, node.Token.Line)

	// 10. Negate done to check if NOT done (continue looping)
	c.emitOpCode(vm.OpNot, node.Token.Line)
	c.emitByte(byte(notDoneReg))
	c.emitByte(byte(doneReg))

	// 11. Exit loop if NOT not-done (i.e., if done)
	exitJump := c.emitPlaceholderJump(vm.OpJumpIfFalse, notDoneReg, node.Token.Line)

	// 12. Get result.value
	valueConstIdx := c.chunk.AddConstant(vm.String("value"))
	c.emitGetProp(valueReg, resultReg, valueConstIdx, node.Token.Line)

	// Fast path re-enters here with valueReg/doneReg already set
	if fastToBodyJump >= 0 {
		c.patchJump(fastToBodyJump)
	}

	// 13. Assign value to loop variable
	// Track per-iteration binding registers for let/const loop variables (not var - var is function-scoped)
	// Mark the start of the "try" region for exception-triggered iterator cleanup
	// This covers both variable assignment (which may throw for destructuring) and the loop body
	iteratorCleanupTryStart := len(c.chunk.Code)

	var perIterationRegs []Register
	var perIterationSpills []uint16
	if letStmt, ok := node.Variable.(*parser.LetStatement); ok {
		symbol := c.currentSymbolTable.Define(letStmt.Name.Value, c.regAlloc.Alloc())
		c.regAlloc.Pin(symbol.Register)
		perIterationRegs = append(perIterationRegs, symbol.Register)
		c.emitMove(symbol.Register, valueReg, node.Token.Line)
	} else if constStmt, ok := node.Variable.(*parser.ConstStatement); ok {
		// Use DefineConst (not TDZ) - variable is immediately initialized in for-of
		symbol := c.currentSymbolTable.DefineConst(constStmt.Name.Value, c.regAlloc.Alloc())
		c.regAlloc.Pin(symbol.Register)
		perIterationRegs = append(perIterationRegs, symbol.Register)
		c.emitMove(symbol.Register, valueReg, node.Token.Line)
	} else if varStmt, ok := node.Variable.(*parser.VarStatement); ok {
		// var is function-scoped: one binding, reassigned each iteration, so it
		// gets no per-iteration register. Write through to the binding
		// collectVarDeclarations hoisted - defining a fresh one here shadowed it,
		// so a read after the loop saw the still-undefined hoisted register.
		if !c.storeToHoistedVar(varStmt.Name.Value, valueReg, node.Token.Line) {
			symbol := c.currentSymbolTable.Define(varStmt.Name.Value, c.regAlloc.Alloc())
			c.regAlloc.Pin(symbol.Register)
			c.emitMove(symbol.Register, valueReg, node.Token.Line)
		}
	} else if arrayDestr, ok := node.Variable.(*parser.ArrayDestructuringDeclaration); ok {
		// Array destructuring: for(const [x, y] of arr)
		// Check for null/undefined before destructuring (ECMAScript requirement)
		c.emitDestructuringNullCheck(valueReg, node.Token.Line)
		// Use iterator protocol to destructure the value
		isConst := arrayDestr.IsConst
		err := c.compileForOfArrayDestructuring(arrayDestr, valueReg, isConst, isVarDeclToken(arrayDestr.Token), node.Token.Line)
		if err != nil {
			return BadRegister, err
		}
		// let/const get a fresh binding per iteration; var is one binding.
		if !isVarDeclToken(arrayDestr.Token) {
			regs, spills := c.headPerIterationBindings(arrayDestr)
			perIterationRegs = append(perIterationRegs, regs...)
			perIterationSpills = append(perIterationSpills, spills...)
		}
	} else if objDestr, ok := node.Variable.(*parser.ObjectDestructuringDeclaration); ok {
		// Object destructuring: for(const {x, y} of arr)
		// Check for null/undefined before destructuring (ECMAScript requirement)
		headIsVar := isVarDeclToken(objDestr.Token)
		c.emitDestructuringNullCheck(valueReg, node.Token.Line)
		for _, prop := range objDestr.Properties {
			if prop.Target == nil {
				continue
			}
			extractedReg := c.regAlloc.Alloc()
			tempRegs = append(tempRegs, extractedReg)

			if keyIdent, ok := prop.Key.(*parser.Identifier); ok {
				propConstIdx := c.chunk.AddConstant(vm.String(keyIdent.Value))
				c.emitGetProp(extractedReg, valueReg, propConstIdx, node.Token.Line)
			} else if prop.Key != nil {
				// Computed keys, and literal keys like {0: k, "a-b": v}: evaluate
				// the key and read it with OpGetIndex, which applies ToPropertyKey.
				keyExpr := prop.Key
				if computed, ok := prop.Key.(*parser.ComputedPropertyName); ok {
					keyExpr = computed.Expr
				}
				keyReg := c.regAlloc.Alloc()
				tempRegs = append(tempRegs, keyReg)
				_, err := c.compileNode(keyExpr, keyReg)
				if err != nil {
					return BadRegister, err
				}
				c.emitOpCode(vm.OpGetIndex, node.Token.Line)
				c.emitByte(byte(extractedReg))
				c.emitByte(byte(valueReg))
				c.emitByte(byte(keyReg))
			}

			// Handle assignment with potential default value
			if ident, ok := prop.Target.(*parser.Identifier); ok {
				if err := c.bindForOfHeadTarget(ident, extractedReg, prop.Default, headIsVar, node.Token.Line); err != nil {
					return BadRegister, err
				}
			} else {
				// Nested pattern target (ArrayLiteral or ObjectLiteral).
				// isConst/isVar come from the destructuring declaration's own
				// keyword token - node.Variable IS that declaration for a pattern
				// head, never a Let/Var/ConstStatement, so the old type switch
				// here always fell through and left isConst true.
				if prop.Default != nil {
					// Handle conditional assignment for nested patterns
					err := c.compileConditionalAssignmentForDeclaration(prop.Target, extractedReg, prop.Default, objDestr.IsConst, headIsVar, node.Token.Line)
					if err != nil {
						return BadRegister, err
					}
				} else {
					// Direct nested pattern assignment
					err := c.compileNestedPatternDeclaration(prop.Target, extractedReg, objDestr.IsConst, headIsVar, node.Token.Line)
					if err != nil {
						return BadRegister, err
					}
				}
			}
		}

		// Handle rest property if present
		if objDestr.RestProperty != nil {
			if ident, ok := objDestr.RestProperty.Target.(*parser.Identifier); ok {
				// Create rest object with remaining properties
				err := c.compileObjectRestDeclaration(valueReg, objDestr.Properties, ident.Value, objDestr.IsConst, headIsVar, node.Token.Line)
				if err != nil {
					return BadRegister, err
				}
			}
		}
		// let/const get a fresh binding per iteration; var is one binding.
		if !headIsVar {
			regs, spills := c.headPerIterationBindings(objDestr)
			perIterationRegs = append(perIterationRegs, regs...)
			perIterationSpills = append(perIterationSpills, spills...)
		}
	} else if exprStmt, ok := node.Variable.(*parser.ExpressionStatement); ok {
		// This is an existing variable/pattern being assigned to
		switch target := exprStmt.Expression.(type) {
		case *parser.Identifier:
			symbolRef, definingTable, found := c.currentSymbolTable.Resolve(target.Value)
			_, _, isCaller := c.unresolvedCallerBinding(target.Value, found)
			if isCaller || (found && symbolRef.IsCallerLocal && c.callerScopeDesc != nil) {
				// Direct eval code assigning its caller's binding.
				if err := c.compileIdentifierAssignment(target, valueReg, node.Token.Line); err != nil {
					return BadRegister, err
				}
			} else if !found && c.isImportBinding(target.Value) {
				// Import bindings are immutable.
				c.emitConstAssignmentError(target.Value, node.Token.Line)
			} else if !found {
				// Variable not found in any scope
				// A name that already has a global slot - including this module's own
				// not-yet-compiled top-level declaration, see unresolvedGlobalKey - is
				// resolvable and is assigned in place rather than shadowed (#192).
				// So is any name in strict code, where the store throws if there is
				// no such global.
				if key := c.unresolvedGlobalKey(target.Value); c.chunk.IsStrict || c.GlobalExists(key) {
					c.emitSetGlobal(c.GetOrAssignGlobalIndex(key), valueReg, node.Token.Line)
				} else {
					// In non-strict mode, define a function/global-scoped binding (var semantics)
					scope := c.currentSymbolTable
					for scope.Outer != nil {
						scope = scope.Outer
					}
					reg := c.regAlloc.Alloc()
					tempRegs = append(tempRegs, reg)
					sym := scope.Define(target.Value, reg)
					c.regAlloc.Pin(sym.Register)
					c.emitMove(sym.Register, valueReg, node.Token.Line)
				}
			} else {
				if symbolRef.IsGlobal {
					c.emitSetGlobal(symbolRef.GlobalIndex, valueReg, node.Token.Line)
				} else if !symbolRef.IsSpilled && definingTable != c.currentSymbolTable &&
					c.enclosing != nil && c.isDefinedInEnclosingCompiler(definingTable) {
					// `for (capturedVar of items)` where capturedVar belongs to
					// an enclosing function (#276): symbolRef.Register is a
					// register index in THAT function's frame, not this one -
					// see the identical comment in compileIdentifierAssignment.
					upvalueIndex := c.addFreeSymbol(target, &symbolRef)
					c.emitSetUpvalue(upvalueIndex, valueReg, node.Token.Line)
				} else if symbolRef.IsSpilled {
					c.emitStoreSpill(symbolRef.SpillIndex, valueReg, node.Token.Line)
				} else {
					c.emitMove(symbolRef.Register, valueReg, node.Token.Line)
				}
			}
		case *parser.ArrayLiteral:
			// Array destructuring assignment: for ([x, y] of items)
			// Per ECMAScript spec, array destructuring in for-of MUST use iterator protocol
			if err := c.compileForOfArrayAssignmentWithIterator(target, valueReg, node.Token.Line); err != nil {
				return BadRegister, err
			}
		case *parser.ObjectLiteral:
			// Object destructuring assignment: for ({a, b} of items)
			if err := c.compileNestedObjectDestructuring(target, valueReg, node.Token.Line); err != nil {
				return BadRegister, err
			}
		case *parser.MemberExpression:
			// Member expression: for (obj.x of items) or for (obj[key] of items)
			if err := c.compileAssignmentToMember(target, valueReg, node.Token.Line); err != nil {
				return BadRegister, err
			}
		case *parser.IndexExpression:
			// Index expression: for (arr[idx] of items) or for ([let][1] of items)
			if err := c.compileAssignmentToIndex(target, valueReg, node.Token.Line); err != nil {
				return BadRegister, err
			}
		}
	}

	// 14. Compile loop body
	bodyReg := c.regAlloc.Alloc()
	tempRegs = append(tempRegs, bodyReg)
	bodyResultReg, err := c.compileNode(node.Body, bodyReg)
	if err != nil {
		c.loopContextStack = c.loopContextStack[:len(c.loopContextStack)-1]
		return BadRegister, err
	}
	// If the body produced a value, update completion value V
	if bodyResultReg != BadRegister {
		c.emitMove(hint, bodyResultReg, node.Token.Line)
	}

	// Mark the end of the "try" region for exception-triggered iterator cleanup
	iteratorCleanupTryEnd := len(c.chunk.Code)

	// 15. Patch continue jumps to land here (before next iteration)
	for _, continuePos := range loopContext.ContinuePlaceholderPosList {
		c.patchJump(continuePos)
	}
	c.emitWithTruncate(loopContext.WithDepth, loopContext.WithCount, node.Token.Line)

	// 15a. Per-iteration bindings: close upvalues for let/const loop variables
	// ECMAScript spec: each iteration gets fresh bindings. This ensures closures
	// capture the value at this iteration, not the final value.
	for _, reg := range perIterationRegs {
		c.emitCloseUpvalue(reg, node.Token.Line)
	}
	for _, spillIdx := range perIterationSpills {
		c.emitCloseUpvalueSpill(spillIdx, node.Token.Line)
	}
	// #132: same treatment for let/const/class declared directly in the loop's
	// own body (as opposed to the header binding above).
	c.closeLoopBodyPerIterationBindings(loopContext, node.Token.Line)

	// 16. Jump back to loop start
	c.emitBackwardJump(loopStartPos, node.Token.Line)

	// 17. Patch exit jumps - this is where the loop exits normally when
	// done=true (the fast path has its own exit jump to the same target)
	c.patchJump(exitJump)
	if fastExitJump >= 0 {
		c.patchJump(fastExitJump)
	}

	// 18. Add exception handler for iterator cleanup when exception propagates out
	// Per ECMAScript spec, when an exception propagates out of a for-of loop,
	// iterator.return() must be called with error suppression.
	// Jump over the handler code in normal flow
	skipHandlerJump := c.emitPlaceholderJump(vm.OpJump, 0, node.Token.Line)

	// Exception handler code: call iterator.return() with error suppression, then re-throw
	iteratorCleanupHandlerPC := len(c.chunk.Code)
	if node.IsAsync {
		// AsyncIteratorClose: await return()'s result before the pending
		// completion goes on (so an async generator's finally runs before
		// the enclosing catch), then check it is an object.
		resultReg := c.regAlloc.Alloc()
		flagReg := c.regAlloc.Alloc()
		c.emitOpCode(vm.OpAsyncIteratorCleanupAbrupt, node.Token.Line)
		c.emitByte(byte(iteratorObjReg))
		c.emitByte(byte(resultReg))
		c.emitByte(byte(flagReg))
		skipAwait := c.emitPlaceholderJump(vm.OpJumpIfFalse, flagReg, node.Token.Line)
		c.emitOpCode(vm.OpAwait, node.Token.Line)
		c.emitByte(byte(resultReg))
		c.emitByte(byte(resultReg))
		c.emitTypeGuardIteratorReturn(resultReg, node.Token.Line)
		c.patchJump(skipAwait)
		c.regAlloc.Free(flagReg)
		c.regAlloc.Free(resultReg)
	} else {
		c.emitIteratorCleanupAbrupt(iteratorObjReg, node.Token.Line)
	}
	c.emitHandlePendingAction(node.Token.Line)

	// Patch the skip jump to land after the handler
	c.patchJump(skipHandlerJump)

	// Add the exception handler to the exception table
	// This is an iterator cleanup handler - only triggered by exceptions, not returns
	iteratorCleanupHandler := vm.ExceptionHandler{
		TryStart:          iteratorCleanupTryStart,
		TryEnd:            iteratorCleanupTryEnd,
		HandlerPC:         iteratorCleanupHandlerPC,
		CatchReg:          -1,
		IsCatch:           false,
		IsFinally:         false, // NOT a regular finally - shouldn't intercept returns
		IsIteratorCleanup: true,  // Special handler for iterator cleanup on exception
		FinallyReg:        -1,
	}
	c.chunk.ExceptionTable = append(c.chunk.ExceptionTable, iteratorCleanupHandler)

	// 19. Clean up loop context and patch break jumps
	poppedContext := c.loopContextStack[len(c.loopContextStack)-1]
	c.loopContextStack = c.loopContextStack[:len(c.loopContextStack)-1]

	for _, breakPos := range poppedContext.BreakPlaceholderPosList {
		c.patchJump(breakPos)
	}
	c.emitWithTruncate(poppedContext.WithDepth, poppedContext.WithCount, node.Token.Line)

	// Return completion value
	return hint, nil
}

// compileForOfArrayAssignmentWithIterator uses iterator protocol for array assignment destructuring in for-of
// This handles: for ([x, y] of items) where x, y are already declared
// Per ECMAScript spec 13.7.5.13, array assignment patterns MUST use iterator protocol
func (c *Compiler) compileForOfArrayAssignmentWithIterator(arrayLit *parser.ArrayLiteral, valueReg Register, line int) errors.PaseratiError {
	// Fast path is eligible only without a rest (spread) element; rest still
	// exhausts the iterator via the generic protocol.
	enableFast := true
	for _, element := range arrayLit.Elements {
		if _, ok := element.(*parser.SpreadElement); ok {
			enableFast = false
			break
		}
	}
	st := c.beginArrayDestruct(valueReg, enableFast, line)
	defer c.endArrayDestruct(st)
	iteratorObjReg := st.iterObjReg
	doneReg := st.doneReg

	// Mark the start of the "try" region for exception-triggered iterator cleanup
	// This covers the element iteration where default expressions may throw or yield
	iteratorCleanupTryStart := len(c.chunk.Code)

	// Process each element in the array pattern
	for i, element := range arrayLit.Elements {
		if element == nil {
			// Elision - consume but don't assign
			c.compileDestructNext(st, valueReg, i, BadRegister, true, line)
			continue
		}

		// Check for rest element
		if spreadExpr, ok := element.(*parser.SpreadElement); ok {
			if i != len(arrayLit.Elements)-1 {
				return NewCompileError(arrayLit, "rest element must be last in destructuring pattern")
			}

			// Per ECMAScript spec, evaluate the rest element target FIRST
			// before collecting iterator values
			targetRef, err := c.compileDestructuringTargetRef(spreadExpr.Argument, line)
			if err != nil {
				return err
			}

			// Collect remaining values into array
			// IMPORTANT: Pass doneReg so it gets updated before each next() call.
			// This ensures if next() throws during rest iteration, done=true and we don't call return().
			restArrayReg := c.regAlloc.Alloc()
			err = c.compileIteratorToArrayWithDone(iteratorObjReg, restArrayReg, doneReg, line)
			if err != nil {
				c.regAlloc.Free(restArrayReg)
				c.freeDestructuringTargetRef(targetRef)
				return err
			}

			// Assign to target using pre-evaluated reference
			err = c.assignToDestructuringTargetRef(targetRef, restArrayReg, line)
			c.regAlloc.Free(restArrayReg)
			c.freeDestructuringTargetRef(targetRef)
			if err != nil {
				return err
			}
			c.emitLoadTrue(doneReg, line)
			break
		}

		// Per ECMAScript 13.15.5.6, evaluate the target reference BEFORE calling iterator.next()
		// This is critical for correct evaluation order - if target evaluation throws,
		// next() should not have been called yet, and return() should be called to close iterator.

		// First, parse the target and default expressions
		var target parser.Expression
		var defaultExpr parser.Expression

		if assignExpr, ok := element.(*parser.AssignmentExpression); ok && assignExpr.Operator == "=" {
			target = assignExpr.Left
			defaultExpr = assignExpr.Value
		} else {
			target = element
		}

		// Step 1: Evaluate target reference FIRST (this may throw, which triggers iterator cleanup)
		targetRef, err := c.compileDestructuringTargetRef(target, line)
		if err != nil {
			return err
		}

		// Step 2: NOW get the value (fast index read or iterator.next())
		extractedReg := c.regAlloc.Alloc()
		c.compileDestructNext(st, valueReg, i, extractedReg, false, line)

		// Step 3: Complete assignment using the pre-evaluated reference
		if defaultExpr != nil {
			// For default values, we need the conditional assignment pattern
			// But we already evaluated the target reference, so we need to handle this carefully
			// The conditional check and default compilation can proceed, then we assign
			err := c.compileConditionalAssignmentWithTargetRef(targetRef, extractedReg, defaultExpr, line)
			c.regAlloc.Free(extractedReg)
			c.freeDestructuringTargetRef(targetRef)
			if err != nil {
				return err
			}
		} else {
			err := c.assignToDestructuringTargetRef(targetRef, extractedReg, line)
			c.regAlloc.Free(extractedReg)
			c.freeDestructuringTargetRef(targetRef)
			if err != nil {
				return err
			}
		}
	}

	// Call iterator cleanup (this will validate return() result is an object) - normal path
	c.emitIteratorCleanupWithDone(iteratorObjReg, doneReg, line)

	// Mark end of try region for iterator cleanup AFTER normal cleanup code
	// This ensures the try region covers the resume point after a yield, since
	// generators save the PC of the next instruction (not the yield itself)
	iteratorCleanupTryEnd := len(c.chunk.Code)

	// Add exception handler for iterator cleanup when exception propagates out
	// Per ECMAScript spec, when an exception/return propagates out during destructuring,
	// iterator.return() must be called with error suppression.
	// Jump over the handler code in normal flow
	skipHandlerJump := c.emitPlaceholderJump(vm.OpJump, 0, line)

	// Exception handler code: call iterator.return() if not done, with error suppression, then re-throw
	// Using IfNotDone variant ensures we don't call return() when next() throws (done is already true)
	iteratorCleanupHandlerPC := len(c.chunk.Code)
	c.emitIteratorCleanupAbruptIfNotDone(iteratorObjReg, doneReg, line)
	c.emitHandlePendingAction(line)

	// Patch the skip jump to land after the handler
	c.patchJump(skipHandlerJump)

	// Add the exception handler to the exception table
	// This is an iterator cleanup handler - only triggered by exceptions/returns, not normal flow
	iteratorCleanupHandler := vm.ExceptionHandler{
		TryStart:          iteratorCleanupTryStart,
		TryEnd:            iteratorCleanupTryEnd,
		HandlerPC:         iteratorCleanupHandlerPC,
		CatchReg:          -1,
		IsCatch:           false,
		IsFinally:         false, // NOT a regular finally - shouldn't intercept normal returns
		IsIteratorCleanup: true,  // Special handler for iterator cleanup on exception
		FinallyReg:        -1,
	}
	c.chunk.ExceptionTable = append(c.chunk.ExceptionTable, iteratorCleanupHandler)

	return nil
}

// compileForOfArrayDestructuring uses iterator protocol to destructure array patterns in for-of loops
// bindForOfHeadTarget binds one identifier target of a for-of head's
// destructuring pattern.
//
// `var` is function-scoped: one binding, reassigned each iteration, so it writes
// through to the binding collectVarDeclarations hoisted (see storeToHoistedVar).
// Defining a fresh register in the loop's own scope instead left the name
// unresolvable once the loop scope was popped, so `for (var {w} of xs)` followed
// by a read of w threw ReferenceError. let/const keep their per-iteration
// register.
func (c *Compiler) bindForOfHeadTarget(ident *parser.Identifier, valueReg Register, defaultExpr parser.Expression, isVar bool, line int) errors.PaseratiError {
	if isVar {
		return c.defineIdentWithOptionalDefault(ident.Value, false, true, valueReg, defaultExpr, line)
	}
	symbol := c.currentSymbolTable.Define(ident.Value, c.regAlloc.Alloc())
	c.regAlloc.Pin(symbol.Register)
	if defaultExpr != nil {
		targetIdent := &parser.Identifier{Token: ident.Token, Value: ident.Value}
		return c.compileConditionalAssignment(targetIdent, valueReg, defaultExpr, line)
	}
	c.emitMove(symbol.Register, valueReg, line)
	return nil
}

func (c *Compiler) compileForOfArrayDestructuring(arrayDestr *parser.ArrayDestructuringDeclaration, valueReg Register, isConst bool, isVar bool, line int) errors.PaseratiError {
	// Set up the destructuring source. Without a rest element and over a pristine
	// array at runtime, elements are read by index and the iterator protocol is
	// skipped (see beginArrayDestruct).
	enableFast := arrayDeclPatternFastEligible(arrayDestr.Elements)
	st := c.beginArrayDestruct(valueReg, enableFast, line)
	defer c.endArrayDestruct(st)
	iteratorObjReg := st.iterObjReg
	doneReg := st.doneReg

	// Mark the start of the "try" region for exception-triggered iterator cleanup
	// This covers the element iteration where default expressions may throw or yield
	iteratorCleanupTryStart := len(c.chunk.Code)

	// For each element, produce the next value (fast index read or iterator.next())
	for idx, element := range arrayDestr.Elements {
		if element.Target == nil {
			// Elision: consume iterator value but don't bind
			c.compileDestructNext(st, valueReg, idx, BadRegister, true, line)
			continue
		}

		if element.IsRest {
			// Rest element: collect all remaining iterator values into an array
			// IMPORTANT: Pass doneReg so it gets updated before each next() call.
			// This ensures if next() throws during rest iteration, done=true and we don't call return().
			restArrayReg := c.regAlloc.Alloc()
			err := c.compileIteratorToArrayWithDone(iteratorObjReg, restArrayReg, doneReg, line)
			if err != nil {
				c.regAlloc.Free(restArrayReg)
				return err
			}

			// Bind rest array to target
			if ident, ok := element.Target.(*parser.Identifier); ok {
				err := c.bindForOfHeadTarget(ident, restArrayReg, nil, isVar, line)
				c.regAlloc.Free(restArrayReg)
				if err != nil {
					return err
				}
			} else {
				// Nested pattern: [...[x, y]]
				err := c.compileNestedPatternDeclaration(element.Target, restArrayReg, isConst, isVar, line)
				c.regAlloc.Free(restArrayReg)
				if err != nil {
					return err
				}
			}
			// Rest is last, iterator is exhausted
			c.emitLoadTrue(doneReg, line)
			break
		}

		// Regular element: get next value (fast index read or iterator.next())
		extractedReg := c.regAlloc.Alloc()
		c.compileDestructNext(st, valueReg, idx, extractedReg, false, line)

		// Handle assignment based on target type
		if ident, ok := element.Target.(*parser.Identifier); ok {
			err := c.bindForOfHeadTarget(ident, extractedReg, element.Default, isVar, line)
			c.regAlloc.Free(extractedReg)
			if err != nil {
				return err
			}
		} else {
			// Nested pattern
			if element.Default != nil {
				err := c.compileConditionalAssignmentForDeclaration(element.Target, extractedReg, element.Default, isConst, isVar, line)
				c.regAlloc.Free(extractedReg)
				if err != nil {
					return err
				}
			} else {
				err := c.compileNestedPatternDeclaration(element.Target, extractedReg, isConst, isVar, line)
				c.regAlloc.Free(extractedReg)
				if err != nil {
					return err
				}
			}
		}
	}

	// Close the iterator if not done (normal path)
	c.emitIteratorCleanupWithDone(iteratorObjReg, doneReg, line)

	// Mark end of try region for iterator cleanup AFTER normal cleanup code
	// This ensures the try region covers the resume point after a yield, since
	// generators save the PC of the next instruction (not the yield itself)
	iteratorCleanupTryEnd := len(c.chunk.Code)

	// Add exception handler for iterator cleanup when exception propagates out
	// Per ECMAScript spec, when an exception/return propagates out during destructuring,
	// iterator.return() must be called with error suppression.
	// Jump over the handler code in normal flow
	skipHandlerJump := c.emitPlaceholderJump(vm.OpJump, 0, line)

	// Exception handler code: call iterator.return() if not done, with error suppression, then re-throw
	// Using IfNotDone variant ensures we don't call return() when next() throws (done is already true)
	iteratorCleanupHandlerPC := len(c.chunk.Code)
	c.emitIteratorCleanupAbruptIfNotDone(iteratorObjReg, doneReg, line)
	c.emitHandlePendingAction(line)

	// Patch the skip jump to land after the handler
	c.patchJump(skipHandlerJump)

	// Add the exception handler to the exception table
	// This is an iterator cleanup handler - only triggered by exceptions/returns, not normal flow
	iteratorCleanupHandler := vm.ExceptionHandler{
		TryStart:          iteratorCleanupTryStart,
		TryEnd:            iteratorCleanupTryEnd,
		HandlerPC:         iteratorCleanupHandlerPC,
		CatchReg:          -1,
		IsCatch:           false,
		IsFinally:         false, // NOT a regular finally - shouldn't intercept normal returns
		IsIteratorCleanup: true,  // Special handler for iterator cleanup on exception
		FinallyReg:        -1,
	}
	c.chunk.ExceptionTable = append(c.chunk.ExceptionTable, iteratorCleanupHandler)

	return nil
}
