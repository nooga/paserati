package compiler

import (
	"fmt"

	"github.com/nooga/paserati/pkg/errors"
	"github.com/nooga/paserati/pkg/lexer"
	"github.com/nooga/paserati/pkg/parser"
	"github.com/nooga/paserati/pkg/vm"
)

// closureBindingDest picks the destination register for a closure being bound to
// `name` in a let/const declaration, and reports whether the binding was
// predefined as a spilled TDZ slot by the block-predefine pass.
//
// The spilled case is the subtle one: when register pressure forces the binding
// into a spill slot, the predefine pass writes only the TDZ sentinel there. The
// closure must still be built in a real register and then written back to the
// slot (see finalizeClosureBinding) — reusing the spilled symbol's zero-valued
// Register field (0 != nilRegister) would silently target R0 and leave the slot
// holding the sentinel, so `f()` later reads an uninitialized value.
//
// The global case has the identical register-aliasing hazard, but a
// different fix: a top-level `let`/`const`/`var`/function-value binding's own
// TDZ/hoisting predefine pass (see compileProgram) already marks the symbol
// IsGlobal with a real GlobalIndex before this statement compiles - only its
// Register field is a stale, meaningless zero value (global reads/writes go
// through GlobalIndex via OpGetGlobal/OpSetGlobal, never a register), so
// `sym.Register != nilRegister` alone can't tell "this binding has a real,
// still-live register" from "this is a global whose Register field just
// happens to read as 0". Reusing it directly (as this function used to,
// missing the IsGlobal check the sibling non-function value branch in
// compileLetStatement/compileConstStatement already has) aliases the
// closure's destination onto whatever unrelated register happens to share
// that same stale number - harmless by accident as long as nothing else ever
// frees or reallocates that number, but a real, silent correctness bug once
// something does (see paserati#426, where fixing an unrelated register leak
// unmasked this: the closure's destination collided with the enclosing
// program's own completion-value register once it stopped being permanently,
// accidentally reserved by the leak).
//
// The fix for the global case is to leave its *existing* IsGlobal symbol
// table entry untouched and just hand back a plain temp register to build the
// closure in: a self-reference inside the closure body then resolves `name`
// through that same still-global symbol via ordinary OpGetGlobal/OpSetGlobal,
// exactly like every other reference to it, needing no register or upvalue
// capture at all. The caller copies the finished closure out of the temp and
// into the global slot, then frees it (see the callers' post-storage
// c.regAlloc.Free calls, paserati#426).
//
// Shadowing it instead with a *fresh local* binding (this function's earlier
// fix attempt, and its original bug before that) breaks self-reference
// differently depending on direction: a plain read of `name` inside the body
// happens to fall back to a *different* special case built for this exact
// module-level shape (see the `symbolRef.Register == nilRegister` handling in
// the Identifier read path, compiler.go, added for #106) and still resolves
// to the correct global - but a *write* (`name = ...`) has no equivalent
// fallback and instead captures the shadow binding as a genuine upvalue,
// recording the register it was given. A fresh local binding's register
// field starts at the nilRegister (255) sentinel until the closure is done
// compiling, so that captured upvalue index is invalid the moment anything
// (even just freeing the temp below) treats it as live - "Invalid local
// register index 255 for upvalue capture" - and reusing a real, live-looking
// register instead just aliases the write onto the wrong storage entirely,
// since every other reference to `name` still resolves via GlobalIndex, not
// that register. See paserati#449 (`let a = function () { a = 1; }` at
// top-level/module scope failing to compile, then - once fixed by way of a
// fresh local register instead of leaving the global alone - "fixed" into
// silently writing the wrong place: `a()` then returning the closure itself
// instead of the reassigned value).
func (c *Compiler) closureBindingDest(name string) (reg Register, spilled bool, spillIdx uint16, updateTable *SymbolTable) {
	if sym, definingTable, found := c.currentSymbolTable.Resolve(name); found {
		if sym.IsSpilled {
			return c.regAlloc.Alloc(), true, sym.SpillIndex, nil
		}
		if sym.IsGlobal {
			// Ensure the global binding exists in the *current* symbol table,
			// not just wherever Resolve found it. A top-level `var` inside a
			// nested block (e.g. `try { var f = function(){...} }`) resolves
			// here via the Outer chain - the symbol itself lives in the
			// script's root table, installed by the earlier var-hoisting
			// pass, while c.currentSymbolTable is the try-block's own child
			// table. finalizeClosureBinding below records the closure's temp
			// register via UpdateRegister(name, ...), which only mutates the
			// table it's called on - so without this, it panics with
			// "Symbol not found in current scope" the first time this global
			// is reached from a nested scope. Defining it into the current
			// table (same GlobalIndex, so still the same heap slot) mirrors
			// what the non-function-value branches already do in this
			// situation and keeps every scope's own copy self-consistent.
			c.currentSymbolTable.DefineGlobal(name, sym.GlobalIndex)
			return c.regAlloc.Alloc(), false, 0, c.currentSymbolTable
		}
		if sym.Register != nilRegister {
			// Same cross-scope hazard as the IsGlobal case above, but a
			// function-scope `var` can't be aliased into the current
			// (block-local) table the same way: c.freeScopeRegisters, called
			// when the enclosing block exits, reclaims every non-global,
			// non-spilled register still on record in that block's own
			// table - including one that's really owned by the *enclosing*
			// function scope, since a plain `var` predefined via the
			// function's own hoisting pass isn't marked IsGlobal or
			// IsSpilled. Aliasing it here would get it freed the moment the
			// block ends even though `f` is still live afterward (see
			// paserati#476: `var f = function(){}` inside a bare block,
			// referenced after the block). Instead, hand back the table
			// Resolve actually found it in, so finalizeClosureBinding can
			// update the register there directly without ever touching
			// c.currentSymbolTable.
			return sym.Register, false, 0, definingTable
		}
	}
	// Not predefined (or predefined without a real, live register, and not
	// global): define temporarily so the body can self-reference, and
	// allocate a fresh register. This path is for genuinely local bindings
	// that reach here without ever having a real register (e.g. inside a
	// `with` block or eval-created scope) - left exactly as before this
	// file's #449 fix: some of those special-cased contexts key off the
	// nilRegister sentinel to fall back to their own resolution (with-object
	// lookup, caller-scope lookup, etc.), so defining with a fresh real
	// register here instead regressed them (see the with-statement and
	// eval-adjacent test262 fallout from an earlier version of this fix).
	// The #449 global-scope case above never reaches this fallback at all -
	// it's handled entirely by the sym.IsGlobal branch.
	c.currentSymbolTable.Define(name, nilRegister)
	return c.regAlloc.Alloc(), false, 0, c.currentSymbolTable
}

// finalizeClosureBinding records the register holding a freshly emitted closure
// for `name`. For a spilled binding it writes the closure into the spill slot and
// frees the temp; otherwise it points the symbol at the closure register, in the
// symbol table that owns it (see closureBindingDest's updateTable, which may not
// be c.currentSymbolTable when `name` is a var hoisted to an enclosing scope).
func (c *Compiler) finalizeClosureBinding(name string, reg Register, spilled bool, spillIdx uint16, updateTable *SymbolTable, line int) {
	if spilled {
		c.emitStoreSpill(spillIdx, reg, line)
		c.regAlloc.Free(reg)
		return
	}
	updateTable.UpdateRegister(name, reg)
}

func (c *Compiler) compileLetStatement(node *parser.LetStatement, hint Register) (Register, errors.PaseratiError) {
	if node.Declare {
		return BadRegister, nil
	}
	// Process all variable declarations in the statement
	for _, declarator := range node.Declarations {
		if declarator.Name != nil && declarator.Name.Value == "arguments" {
			c.hasLexicalArguments = true
		}
		// Set current declarator in legacy fields for backward compatibility
		node.Name = declarator.Name
		node.Value = declarator.Value
		node.ComputedType = declarator.ComputedType

		// Strict mode validation: FutureReservedWords cannot be used as variable names
		if c.chunk.IsStrict && isFutureReservedWord(declarator.Name.Value) {
			c.addError(declarator.Name, fmt.Sprintf("SyntaxError: Unexpected strict mode reserved word '%s'", declarator.Name.Value))
		}

		// debug disabled
		var valueReg Register = nilRegister
		var err errors.PaseratiError
		isValueFunc := false // Flag to track if value is a function literal

		if funcLit, ok := node.Value.(*parser.FunctionLiteral); ok {
			isValueFunc = true
			// --- Handle let f = function g() {} or let f = function() {} ---
			// 1. Pick the destination register (reusing a predefined TDZ register, or
			//    a temp for a spilled binding); define temporarily for recursion.
			closureReg, spilled, spillIdx, updateTable := c.closureBindingDest(node.Name.Value)

			// 2. Compile the function literal body.
			//    Pass the variable name (f) as the hint for the function object's name
			//    if the function literal itself is anonymous.
			funcConstIndex, freeSymbols, err := c.compileFunctionLiteral(funcLit, node.Name.Value)
			if err != nil {
				// Error already added to c.errors by compileFunctionLiteral
				return BadRegister, nil // Return nil error here, main error is tracked
			}
			// 3. Closure register is already set above
			// debug disabled
			c.emitClosure(closureReg, funcConstIndex, funcLit, freeSymbols)

			// 4. Record the closure register (or store it back to the spill slot).
			c.finalizeClosureBinding(node.Name.Value, closureReg, spilled, spillIdx, updateTable, node.Name.Token.Line)

			// Smart pinning: Don't pin here - register will be pinned when/if captured by inner closure

			// The variable's value (the closure) is now set.
			// We don't need to assign to valueReg anymore for this path.

		} else if arrowFunc, ok := node.Value.(*parser.ArrowFunctionLiteral); ok {
			isValueFunc = true
			// --- Handle let f = () => {} ---
			// 1. Pick the destination register (reusing a predefined TDZ register, or
			//    a temp for a spilled binding); define temporarily for recursion.
			closureReg, spilled, spillIdx, updateTable := c.closureBindingDest(node.Name.Value)

			// 2. Compile the arrow function with variable name as the name hint
			//    Per ECMAScript spec, anonymous arrow functions infer name from variable
			funcConstIndex, freeSymbols, err := c.compileArrowFunctionWithName(arrowFunc, node.Name.Value)
			if err != nil {
				return BadRegister, nil
			}
			// 3. Closure register is already set above
			// Create a minimal FunctionLiteral for emitClosure
			var body *parser.BlockStatement
			if blockBody, ok := arrowFunc.Body.(*parser.BlockStatement); ok {
				body = blockBody
			} else {
				body = &parser.BlockStatement{}
			}
			minimalFuncLit := &parser.FunctionLiteral{Token: arrowFunc.Token, Body: body}
			c.emitClosure(closureReg, funcConstIndex, minimalFuncLit, freeSymbols)

			// 4. Record the closure register (or store it back to the spill slot).
			c.finalizeClosureBinding(node.Name.Value, closureReg, spilled, spillIdx, updateTable, node.Name.Token.Line)

		} else if classExpr, ok := node.Value.(*parser.ClassExpression); ok {
			// --- Handle let C = class {} or let C = class D {} ---
			// For anonymous class expressions, infer name from variable binding for .name property
			// but use a prefix to indicate this is inferred (so no inner binding is created)
			// For named class expressions, keep the class's own name
			if classExpr.Name == nil {
				// Anonymous class - set name from variable binding with inferred marker
				// The __Inferred__ prefix tells compileClassExpression not to create an inner binding
				classExpr.Name = &parser.Identifier{
					Token: classExpr.Token,
					Value: "__Inferred__" + node.Name.Value,
				}
			}
			// Now compile normally - reuse predefined TDZ register if present (but not
			// for globals/spilled). A spilled binding compiles into a temp and is then
			// written back to its slot: reusing the symbol's zero-valued Register (0 !=
			// nilRegister) would move the class into R0 and leave the slot holding the
			// TDZ sentinel, so later reads see an uninitialized value.
			sym, _, found := c.currentSymbolTable.Resolve(node.Name.Value)
			classSpilled := found && sym.IsSpilled
			if found && sym.Register != nilRegister && !sym.IsGlobal && !sym.IsSpilled {
				valueReg = sym.Register
			} else {
				valueReg = c.regAlloc.Alloc()
			}
			_, err = c.compileNode(classExpr, valueReg)
			if err != nil {
				return BadRegister, err
			}
			if classSpilled {
				c.emitStoreSpill(sym.SpillIndex, valueReg, node.Name.Token.Line)
				c.regAlloc.Free(valueReg)
				c.currentSymbolTable.InitializeTDZ(node.Name.Value)
				c.trackIfLoopBodyLocal(node.Name.Value) // #132
				continue
			}

		} else if node.Value != nil {
			// Compile other value types normally
			// Use existing predefined register if present
			var targetReg Register
			useSpilling := false
			var spillIdx uint16
			// Check for existing local register. Exclude globals (they use heap, not registers)
			// and spilled vars (they use spill slots). Also check Register != nilRegister to
			// ensure it's actually a valid register allocation.
			if sym, _, found := c.currentSymbolTable.Resolve(node.Name.Value); found && sym.IsSpilled {
				// Predefined as spilled by the block-predefine pass: the initializer must
				// be written back into that same slot. Reusing the symbol's zero-valued
				// Register (0 != nilRegister) would move the value into R0 and leave the
				// slot holding the TDZ sentinel, so later reads/captures see uninitialized.
				useSpilling = true
				spillIdx = sym.SpillIndex
				targetReg = c.regAlloc.Alloc()
			} else if sym, _, found := c.currentSymbolTable.Resolve(node.Name.Value); found && sym.Register != nilRegister && !sym.IsGlobal {
				targetReg = sym.Register
			} else {
				// Try to allocate for the new variable (using lower threshold)
				var ok bool
				targetReg, ok = c.regAlloc.TryAllocForVariable()
				if !ok {
					// Variable register threshold reached, use spilling
					useSpilling = true
					spillIdx = c.AllocSpillSlot()
					// Allocate temp register for compilation (will be freed after)
					targetReg = c.regAlloc.Alloc()
				}
			}
			_, err = c.compileNode(node.Value, targetReg)
			if err != nil {
				return BadRegister, err
			}
			if useSpilling {
				// Store value to spill slot and free temp register
				c.emitStoreSpill(spillIdx, targetReg, node.Name.Token.Line)
				c.regAlloc.Free(targetReg)
				// Define the variable as spilled
				c.currentSymbolTable.DefineSpilled(node.Name.Value, spillIdx)
				c.trackIfLoopBodyLocal(node.Name.Value) // #132
				// Skip normal valueReg assignment since we've handled it
				continue
			}
			valueReg = targetReg
		} // else: node.Value is nil (implicit undefined handled below)

		// Handle implicit undefined (`let x;`)
		if valueReg == nilRegister && !isValueFunc {
			// Check if we're in global scope first
			isGlobalScope := c.enclosing == nil && c.currentSymbolTable.Outer == nil && !c.isIndirectEval
			// Check if this is an eval-created binding that needs heap storage for deletion
			useHeapForEval := c.ShouldUseHeapForEvalBinding(node.Name.Value)
			if isGlobalScope || useHeapForEval {
				// Global scope or eval-created binding: use heap storage.
				// Namespace the heap key only for a true top-level module
				// declaration (isGlobalScope), not an eval-created binding
				// (useHeapForEval) - eval's own bindings must stay plain-keyed
				// (see moduleGlobalKey, #103/#106).
				key := node.Name.Value
				if isGlobalScope {
					key = c.moduleGlobalKey(key)
				}
				undefReg := c.regAlloc.Alloc()
				c.emitLoadUndefined(undefReg, node.Name.Token.Line)
				globalIdx := c.GetOrAssignGlobalIndex(key)
				c.emitSetGlobalInit(globalIdx, undefReg, node.Name.Token.Line) // TDZ init
				c.currentSymbolTable.DefineGlobal(node.Name.Value, globalIdx)
				c.regAlloc.Free(undefReg)
			} else {
				// Local scope: try to allocate register, fall back to spilling
				if sym, _, found := c.currentSymbolTable.Resolve(node.Name.Value); found && sym.IsSpilled {
					// Predefined as spilled: the slot holds the TDZ sentinel, so store
					// undefined into it. Reusing the zero-valued Register (0 != nilRegister)
					// would target R0 and leave the slot uninitialized, so a later
					// `typeof x` / `x === undefined` reads a stale value.
					tempReg := c.regAlloc.Alloc()
					c.emitLoadUndefined(tempReg, node.Name.Token.Line)
					c.emitStoreSpill(sym.SpillIndex, tempReg, node.Name.Token.Line)
					c.regAlloc.Free(tempReg)
				} else if sym, _, found := c.currentSymbolTable.Resolve(node.Name.Value); found && sym.Register != nilRegister {
					c.emitLoadUndefined(sym.Register, node.Name.Token.Line)
				} else {
					undefReg, ok := c.regAlloc.TryAllocForVariable()
					if ok {
						c.emitLoadUndefined(undefReg, node.Name.Token.Line)
						c.currentSymbolTable.Define(node.Name.Value, undefReg)
					} else {
						// Variable register threshold reached, use spilling
						spillIdx := c.AllocSpillSlot()
						tempReg := c.regAlloc.Alloc()
						c.emitLoadUndefined(tempReg, node.Name.Token.Line)
						c.emitStoreSpill(spillIdx, tempReg, node.Name.Token.Line)
						c.regAlloc.Free(tempReg)
						c.currentSymbolTable.DefineSpilled(node.Name.Value, spillIdx)
					}
				}
			}
		} else if !isValueFunc {
			// Define symbol ONLY for non-function values.
			// Function assignments were handled above by UpdateRegister.
			// debug disabled
			// Check if we're in global scope: no enclosing compiler AND no outer symbol table
			// For indirect eval, let/const should be local even at top level
			isGlobalScope := c.enclosing == nil && c.currentSymbolTable.Outer == nil && !c.isIndirectEval
			// Check if this is an eval-created binding that needs heap storage for deletion
			useHeapForEval := c.ShouldUseHeapForEvalBinding(node.Name.Value)
			if isGlobalScope || useHeapForEval {
				// Global scope or eval-created binding: use heap storage.
				// Namespace only for a true top-level module declaration, not
				// an eval-created binding (see moduleGlobalKey, #103/#106).
				key := node.Name.Value
				if isGlobalScope {
					key = c.moduleGlobalKey(key)
				}
				globalIdx := c.GetOrAssignGlobalIndex(key)
				c.emitSetGlobalInit(globalIdx, valueReg, node.Name.Token.Line)
				c.currentSymbolTable.DefineGlobal(node.Name.Value, globalIdx)
				// valueReg is guaranteed a fresh temp here (the branch that
				// computed it explicitly excludes reusing sym.Register for an
				// already-global symbol - see TryAllocForVariable() above) -
				// its value now lives in the global slot, and every future
				// reference to this name resolves via OpGetGlobal, never this
				// register again. Free it now instead of leaking it for the
				// rest of the module's compilation: a module with many
				// top-level `let`/`const` declarations (a common bundler/
				// codegen output shape - e.g. @aws-sdk/client-s3's
				// Aws_restXml.js hoists 720 short-name string constants this
				// way) would otherwise exhaust the 255-register budget purely
				// from this leak, with genuinely at most one such register
				// ever live at a time. See paserati#426.
				c.regAlloc.Free(valueReg)
			} else {
				// Local scope (function or enclosed block): use local symbol table
				if sym, _, found := c.currentSymbolTable.Resolve(node.Name.Value); found && sym.Register != nilRegister {
					debugPrintf("// [LetStatement] '%s' already predefined in R%d, moving from valueReg=R%d (symbolTable=%p)\n", node.Name.Value, sym.Register, valueReg, c.currentSymbolTable)
					c.emitMove(sym.Register, valueReg, node.Name.Token.Line)
				} else {
					debugPrintf("// [LetStatement] '%s' not predefined, defining in R%d (symbolTable=%p)\n", node.Name.Value, valueReg, c.currentSymbolTable)
					c.currentSymbolTable.Define(node.Name.Value, valueReg)
					// Smart pinning: Don't pin here - register will be pinned when/if captured by inner closure
				}
			}
		} else {
			// Function value - check if it should be global or eval-created
			// For indirect eval, let/const should be local even at top level
			isGlobalScope := c.enclosing == nil && c.currentSymbolTable.Outer == nil && !c.isIndirectEval
			// Check if this is an eval-created binding that needs heap storage for deletion
			useHeapForEval := c.ShouldUseHeapForEvalBinding(node.Name.Value)
			if isGlobalScope || useHeapForEval {
				// Top-level function or eval-created binding: use heap storage.
				// Namespace only for a true top-level module declaration, not
				// an eval-created binding (see moduleGlobalKey, #103/#106).
				key := node.Name.Value
				if isGlobalScope {
					key = c.moduleGlobalKey(key)
				}
				globalIdx := c.GetOrAssignGlobalIndex(key)
				// Get the closure register from the symbol table
				symbolRef, _, found := c.currentSymbolTable.Resolve(node.Name.Value)
				if found && symbolRef.Register != nilRegister {
					c.emitSetGlobalInit(globalIdx, symbolRef.Register, node.Name.Token.Line)
					// Update the symbol to be global
					c.currentSymbolTable.DefineGlobal(node.Name.Value, globalIdx)
					// Smart pinning: Don't pin here - register will be pinned when/if captured by inner closure
					// Free the closure register now that the closure lives in
					// the global slot - Free() is a safe no-op if a closure
					// defined later already captured it as an upvalue (pinned
					// registers are skipped). See the identical comment on the
					// non-function value branch above (paserati#426).
					c.regAlloc.Free(symbolRef.Register)
				}
			}
		}
		// Mark TDZ as initialized now that the let declaration has been processed
		c.currentSymbolTable.InitializeTDZ(node.Name.Value)
		c.trackIfLoopBodyLocal(node.Name.Value) // #132
	} // end for declarator

	return BadRegister, nil
}

func (c *Compiler) compileVarStatement(node *parser.VarStatement, hint Register) (Register, errors.PaseratiError) {
	if node.Declare {
		return BadRegister, nil
	}
	// Process all variable declarations in the statement
	for _, declarator := range node.Declarations {
		// Strict mode check: 'var arguments' and 'var eval' are forbidden in strict mode
		// This applies to all code, not just direct eval
		if c.chunk.IsStrict && declarator.Name != nil {
			if declarator.Name.Value == "arguments" || declarator.Name.Value == "eval" {
				c.addErrorWithCode(declarator.Name, errors.TS1100, fmt.Sprintf("Invalid use of '%s' in strict mode.", declarator.Name.Value))
				return BadRegister, nil
			}
		}

		// EvalDeclarationInstantiation (ECMA-262 19.2.1.3 step 3): a sloppy
		// eval's `var arguments` is a SyntaxError when a binding of that name
		// sits between the eval's lexical environment and its variable
		// environment. Only 'arguments' is tracked here.
		if c.callerScopeDesc != nil && declarator.Name != nil && declarator.Name.Value == "arguments" {
			// In a parameter initializer the parameters (and a non-arrow
			// function's arguments object) live in an environment inside the
			// var environment that eval's vars land in.
			if c.callerScopeDesc.InDefaultParameterScope && c.callerScopeDesc.ParamScopeHasArguments {
				c.addError(declarator.Name, "SyntaxError: 'var arguments' not allowed in direct eval in default parameter expression")
				return BadRegister, nil
			}
			// In the body only a lexical (let/const) 'arguments' conflicts;
			// parameters, vars and function declarations share the var
			// environment and are simply reused.
			if !c.callerScopeDesc.InDefaultParameterScope && c.callerScopeDesc.HasLexicalArguments {
				c.addError(declarator.Name, "SyntaxError: 'var arguments' not allowed in direct eval when caller has a lexical arguments binding")
				return BadRegister, nil
			}
		}

		if c.callerScopeDesc != nil && declarator.Name != nil && c.callerScopeDesc.InDefaultParameterScope {
			for _, param := range c.callerScopeDesc.ParameterNames {
				if param == declarator.Name.Value {
					c.addError(declarator.Name, fmt.Sprintf("SyntaxError: Identifier '%s' has already been declared", param))
					return BadRegister, nil
				}
			}
		}

		// Hoist function declarations in var statements similar to Annex B in sloppy mode.
		// If the initializer is a FunctionLiteral with an Identifier name, predefine the name in current scope
		// so that subsequent references within the same block use the local binding rather than a global.
		if funcLit, ok := declarator.Value.(*parser.FunctionLiteral); ok {
			if funcLit.Name != nil {
				if sym, _, found := c.currentSymbolTable.Resolve(declarator.Name.Value); !found || (!sym.IsGlobal && !sym.IsSpilled && sym.Register == nilRegister) {
					// Predefine to enable using it before assignment in the block
					c.currentSymbolTable.Define(declarator.Name.Value, nilRegister)
				}
			}
		}
		// Set current declarator in legacy fields for backward compatibility
		node.Name = declarator.Name
		node.Value = declarator.Value
		node.ComputedType = declarator.ComputedType

		// Strict mode validation: FutureReservedWords cannot be used as variable names
		if c.chunk.IsStrict && isFutureReservedWord(declarator.Name.Value) {
			c.addError(declarator.Name, fmt.Sprintf("SyntaxError: Unexpected strict mode reserved word '%s'", declarator.Name.Value))
		}

		// debug disabled
		var valueReg Register = nilRegister
		var err errors.PaseratiError
		isValueFunc := false        // Flag to track if value is a function literal
		handledInWithBlock := false // Flag to track if handled by with-block special path

		if funcLit, ok := declarator.Value.(*parser.FunctionLiteral); ok {
			isValueFunc = true
			// --- Handle var f = function g() {} or var f = function() {} ---
			// 1. Pick the destination register (reusing a predefined register, a
			//    temp for a spilled binding, or - at global scope - a plain temp
			//    that leaves the existing global symbol alone so a self-
			//    reference inside the body resolves via OpGetGlobal/OpSetGlobal
			//    instead of an invalid upvalue capture; see closureBindingDest).
			closureReg, spilled, spillIdx, updateTable := c.closureBindingDest(node.Name.Value)

			// 2. Compile the function literal body.
			//    Pass the variable name (f) as the hint for the function object's name
			//    if the function literal itself is anonymous.
			funcConstIndex, freeSymbols, err := c.compileFunctionLiteral(funcLit, node.Name.Value)
			if err != nil {
				// Error already added to c.errors by compileFunctionLiteral
				return BadRegister, nil // Return nil error here, main error is tracked
			}
			// 3. Create the closure object in the appropriate register
			c.emitClosure(closureReg, funcConstIndex, funcLit, freeSymbols)

			// 4. Store the closure back into its spill slot, or update the symbol
			//    table entry with the closure register.
			c.finalizeClosureBinding(node.Name.Value, closureReg, spilled, spillIdx, updateTable, node.Name.Token.Line)

			// Smart pinning: Don't pin here - register will be pinned when/if captured by inner closure

			// The variable's value (the closure) is now set.
			// We don't need to assign to valueReg anymore for this path.

		} else if arrowFunc, ok := declarator.Value.(*parser.ArrowFunctionLiteral); ok {
			isValueFunc = true
			// --- Handle var f = () => {} ---
			// 1. Pick the destination register - see the identical comment on
			//    the function-literal branch above.
			closureReg, spilled, spillIdx, updateTable := c.closureBindingDest(node.Name.Value)

			// Compile the arrow function with variable name as the name hint
			funcConstIndex, freeSymbols, err := c.compileArrowFunctionWithName(arrowFunc, node.Name.Value)
			if err != nil {
				return BadRegister, nil
			}
			// Create a minimal FunctionLiteral for emitClosure
			var body *parser.BlockStatement
			if blockBody, ok := arrowFunc.Body.(*parser.BlockStatement); ok {
				body = blockBody
			} else {
				body = &parser.BlockStatement{}
			}
			minimalFuncLit := &parser.FunctionLiteral{Token: arrowFunc.Token, Body: body}
			c.emitClosure(closureReg, funcConstIndex, minimalFuncLit, freeSymbols)

			c.finalizeClosureBinding(node.Name.Value, closureReg, spilled, spillIdx, updateTable, node.Name.Token.Line)

		} else if classExpr, ok := declarator.Value.(*parser.ClassExpression); ok {
			// --- Handle var C = class {} or var C = class D {} ---
			// For anonymous class expressions, infer name from variable binding for .name property
			// but use a prefix to indicate this is inferred (so no inner binding is created)
			// For named class expressions, keep the class's own name
			if classExpr.Name == nil {
				// Anonymous class - set name from variable binding with inferred marker
				classExpr.Name = &parser.Identifier{
					Token: classExpr.Token,
					Value: "__Inferred__" + node.Name.Value,
				}
			}
			// Now compile normally - the class will use its name (either own name or inferred)
			valueReg = c.regAlloc.Alloc()
			_, err = c.compileNode(classExpr, valueReg)
			if err != nil {
				return BadRegister, err
			}

		} else if node.Value != nil {
			// IMPORTANT: Per ECMAScript spec (13.3.2.4), for var declarations with initializers
			// inside a with block, we must ResolveBinding BEFORE evaluating the initializer.
			// This matters when the initializer modifies the binding environment (e.g., delete).
			if c.currentFuncWithDepth > 0 {
				varName := node.Name.Value
				nameIdx := c.chunk.AddConstant(vm.NewString(varName))

				// Determine the local register (255 = no local, falls back to global)
				var localReg Register = 255
				if sym, _, found := c.currentSymbolTable.Resolve(varName); found && sym.Register != nilRegister && !sym.IsGlobal {
					localReg = sym.Register
				} else if c.enclosing == nil {
					// Top-level: ensure global exists (localReg stays 255 for global fallback)
					c.GetOrAssignGlobalIndex(varName)
				} else {
					// Function scope: define the local
					localReg = c.regAlloc.Alloc()
					c.currentSymbolTable.Define(varName, localReg)
				}

				// 1. ResolveBinding FIRST - capture which binding to use
				bindingReg := c.regAlloc.Alloc()
				c.emitResolveWithBinding(bindingReg, int(nameIdx), localReg, node.Name.Token.Line)

				// 2. Then evaluate the initializer
				valueReg = c.regAlloc.Alloc()
				_, err = c.compileNode(node.Value, valueReg)
				if err != nil {
					c.regAlloc.Free(bindingReg)
					return BadRegister, err
				}

				// 3. Then assign using the pre-resolved binding
				c.emitSetWithByBinding(int(nameIdx), valueReg, localReg, bindingReg, node.Name.Token.Line)
				c.regAlloc.Free(valueReg)
				c.regAlloc.Free(bindingReg)

				// Mark as handled to skip the normal assignment path below
				handledInWithBlock = true
			} else {
				// Compile other value types normally (no with block)
				// DON'T defer free - we'll free explicitly below if needed (when it's a temp, not a variable register)
				valueReg = c.regAlloc.Alloc()
				_, err = c.compileNode(node.Value, valueReg)
				if err != nil {
					return BadRegister, err
				}
			}
		} // else: node.Value is nil (implicit undefined handled below)

		// Handle implicit undefined (`var x;`)
		if valueReg == nilRegister && !isValueFunc && !handledInWithBlock {
			// ECMAScript: If the variable is already defined as a PARAMETER,
			// `var x;` should NOT reset it to undefined - it's a no-op for the value.
			// However, for function name bindings (e.g., `function n() { var n; }`),
			// `var n;` should create a new binding initialized to undefined.
			if c.parameterNames != nil && c.parameterNames[node.Name.Value] {
				// Variable is a function parameter - preserve its value
				debugPrintf("// [VarStmt] '%s' is a parameter, skipping undefined init\n", node.Name.Value)
			} else if sym, funcTable := c.findVarInFunctionScope(node.Name.Value); funcTable != nil && sym.Register != nilRegister && !sym.IsGlobal && !sym.IsImmutable && !sym.IsSpilled {
				// Variable was already pre-defined during block var hoisting IN THE CURRENT FUNCTION
				// The register already has undefined loaded, so nothing to do
				// NOTE: Immutable bindings (NFE names) don't count - var shadows them with new binding
				// NOTE: spilled bindings are handled by the IsSpilled branch below (their slot
				// is already undefined from block-predefine); excluded here so R0 isn't mistaken
				// for a real register.
				debugPrintf("// [VarStmt] '%s' was pre-defined in R%d, skipping (already initialized to undefined)\n", node.Name.Value, sym.Register)
			} else if sym, funcTable := c.findVarInFunctionScope(node.Name.Value); funcTable != nil && sym.IsSpilled && !sym.IsImmutable {
				// Variable was pre-defined as spilled IN THE CURRENT FUNCTION, already initialized to undefined
				// NOTE: Immutable bindings (NFE names) don't count - var shadows them with new binding
				debugPrintf("// [VarStmt] '%s' was pre-defined as SPILLED (slot %d), skipping\n", node.Name.Value, sym.SpillIndex)
			} else if c.isSloppyDirectEvalTopLevel() {
				// Hoisting already instantiated the binding (in the caller,
				// its eval env, or the global object); `var x;` stores nothing.
			} else if sym, _, found := c.currentSymbolTable.Resolve(node.Name.Value); found && sym.IsGlobal {
				// ECMAScript: var re-declaration without initializer is a no-op if variable already exists
				// Global variable already exists, skip undefined initialization
				debugPrintf("// [VarStmt] '%s' already exists as global, skipping undefined init\n", node.Name.Value)
			} else {
				// DON'T defer free - we'll track if this becomes a variable register below
				undefReg := c.regAlloc.Alloc()
				c.emitLoadUndefined(undefReg, node.Name.Token.Line)
				valueReg = undefReg
				// Define symbol for the `var x;` case
				// debug disabled
				if c.enclosing == nil {
					// Top-level: use global variable
					globalIdx := c.GetOrAssignGlobalIndex(c.moduleGlobalKey(node.Name.Value))
					c.emitSetGlobal(globalIdx, valueReg, node.Name.Token.Line)
					c.currentSymbolTable.DefineGlobal(node.Name.Value, globalIdx)
					// Mark as non-configurable (DontDelete) only for true top-level var,
					// not for eval-created bindings which should be configurable
					if !c.isIndirectEval && c.callerScopeDesc == nil {
						c.MarkVarGlobal(globalIdx)
					}
					// valueReg was temp for the global, free it
					c.regAlloc.Free(valueReg)
				} else {
					// Function scope: use local symbol table - valueReg becomes the variable's register
					c.currentSymbolTable.Define(node.Name.Value, valueReg)
					// Smart pinning: Don't pin here - register will be pinned when/if captured by inner closure
					// DON'T free valueReg - it's now the variable's permanent register
				}
			}
		} else if !isValueFunc && !handledInWithBlock {
			// Define symbol ONLY for non-function values.
			// Function assignments were handled above by UpdateRegister.
			//
			// IMPORTANT: Inside a with block in the CURRENT function, var initializer assignment
			// should check the with-object first. Per ECMAScript, `var x = value` inside with(obj)
			// should assign to obj.x if obj has property 'x'.
			// NOTE: We use currentFuncWithDepth (not withBlockDepth) because nested functions
			// have their own scope - their var declarations should NOT check an enclosing with-object.
			if c.isSloppyDirectEvalTopLevel() {
				// Direct eval: the binding is the caller's own, one in its
				// eval env, or a global; compileIdentifierAssignment finds it.
				if err := c.compileIdentifierAssignment(node.Name, valueReg, node.Name.Token.Line); err != nil {
					return BadRegister, err
				}
				c.regAlloc.Free(valueReg)
			} else if c.currentFuncWithDepth > 0 {
				varName := node.Name.Value
				nameIdx := c.chunk.AddConstant(vm.NewString(varName))

				// Determine the local register (255 = no local, falls back to global)
				var localReg Register = 255
				if sym, _, found := c.currentSymbolTable.Resolve(varName); found && sym.Register != nilRegister && !sym.IsGlobal {
					localReg = sym.Register
				} else if c.enclosing == nil {
					// Top-level: ensure global exists (localReg stays 255 for global fallback)
					c.GetOrAssignGlobalIndex(varName)
					// Don't define here - OpSetWithOrLocal will handle global fallback
				} else {
					// Function scope: define the local
					localReg = c.regAlloc.Alloc()
					c.currentSymbolTable.Define(varName, localReg)
				}

				// Use OpSetWithOrLocal to assign - checks with-object first, falls back to local/global
				c.emitSetWithOrLocal(int(nameIdx), valueReg, localReg, node.Name.Token.Line)
				c.regAlloc.Free(valueReg)
			} else if sym, _, found := c.currentSymbolTable.Resolve(node.Name.Value); found && sym.IsSpilled {
				// Variable was pre-defined as SPILLED, store to spill slot
				debugPrintf("// [VarStmt] Variable '%s' was pre-defined as SPILLED (slot %d), emitting store from R%d\n", node.Name.Value, sym.SpillIndex, valueReg)
				c.emitStoreSpill(sym.SpillIndex, valueReg, node.Name.Token.Line)
				// valueReg was temp, free it
				c.regAlloc.Free(valueReg)
			} else if sym, _, found := c.currentSymbolTable.Resolve(node.Name.Value); found && sym.Register != nilRegister && !sym.IsGlobal {
				// Variable was pre-defined with a local register, reuse it and emit move
				debugPrintf("// [VarStmt] Variable '%s' was pre-defined in R%d, emitting move from R%d\n", node.Name.Value, sym.Register, valueReg)
				c.emitMove(sym.Register, valueReg, node.Name.Token.Line)
				// valueReg was temp, free it
				c.regAlloc.Free(valueReg)
			} else if c.enclosing == nil {
				// Top-level and not pre-defined: use global variable
				globalIdx := c.GetOrAssignGlobalIndex(c.moduleGlobalKey(node.Name.Value))
				c.emitSetGlobal(globalIdx, valueReg, node.Name.Token.Line)
				c.currentSymbolTable.DefineGlobal(node.Name.Value, globalIdx)
				// Mark as non-configurable (DontDelete) only for true top-level var,
				// not for eval-created bindings which should be configurable
				if !c.isIndirectEval && c.callerScopeDesc == nil {
					c.MarkVarGlobal(globalIdx)
				}
				// valueReg was temp for the global, free it
				c.regAlloc.Free(valueReg)
			} else {
				// Function scope and not pre-defined: use local symbol table - valueReg becomes the variable's register
				debugPrintf("// [VarStmt] Defining '%s' in local symbol table with register R%d\n", node.Name.Value, valueReg)
				c.currentSymbolTable.Define(node.Name.Value, valueReg)
				// Smart pinning: Don't pin here - register will be pinned when/if captured by inner closure
				// DON'T free valueReg - it's now the variable's permanent register
				debugPrintf("// [VarStmt] Successfully defined '%s'\n", node.Name.Value)
			}
		} else if c.isSloppyDirectEvalTopLevel() && !handledInWithBlock {
			// Direct eval: store the function where the binding lives.
			if symbolRef, _, found := c.currentSymbolTable.Resolve(node.Name.Value); found && symbolRef.Register != nilRegister && !symbolRef.IsGlobal && !symbolRef.IsCallerLocal {
				if err := c.compileIdentifierAssignment(node.Name, symbolRef.Register, node.Name.Token.Line); err != nil {
					return BadRegister, err
				}
			}
		} else if c.enclosing == nil && !handledInWithBlock {
			// Top-level function: also set as global
			globalIdx := c.GetOrAssignGlobalIndex(c.moduleGlobalKey(node.Name.Value))
			// Get the closure register from the symbol table
			symbolRef, _, found := c.currentSymbolTable.Resolve(node.Name.Value)
			if found && symbolRef.Register != nilRegister {
				c.emitSetGlobal(globalIdx, symbolRef.Register, node.Name.Token.Line)
				// Update the symbol to be global
				c.currentSymbolTable.DefineGlobal(node.Name.Value, globalIdx)
				// Mark as non-configurable (DontDelete) only for true top-level var,
				// not for eval-created bindings which should be configurable
				if !c.isIndirectEval && c.callerScopeDesc == nil {
					c.MarkVarGlobal(globalIdx)
				}
				// Smart pinning: Don't pin here - register will be pinned when/if captured by inner closure
				// Free the closure register now that the closure lives in the
				// global slot - see the identical comment on let/const's
				// analogous function-value branches (paserati#426). A large
				// bundled CJS file with hundreds of top-level `function`
				// declarations (a common bundler output shape) would
				// otherwise leak one register per declaration.
				c.regAlloc.Free(symbolRef.Register)
			}
		}
	}

	return BadRegister, nil
}

func (c *Compiler) compileConstStatement(node *parser.ConstStatement, hint Register) (Register, errors.PaseratiError) {
	// Ambient declarations produce no runtime code
	if node.Declare {
		return BadRegister, nil
	}
	// Process all constant declarations in the statement
	for _, declarator := range node.Declarations {
		if declarator.Name != nil && declarator.Name.Value == "arguments" {
			c.hasLexicalArguments = true
		}
		// Set current declarator in legacy fields for backward compatibility
		node.Name = declarator.Name
		node.Value = declarator.Value
		node.ComputedType = declarator.ComputedType

		// Strict mode validation: FutureReservedWords cannot be used as variable names
		if c.chunk.IsStrict && isFutureReservedWord(declarator.Name.Value) {
			c.addError(declarator.Name, fmt.Sprintf("SyntaxError: Unexpected strict mode reserved word '%s'", declarator.Name.Value))
		}

		if node.Value == nil {
			// Parser should prevent this, but defensive check
			return BadRegister, NewCompileError(node.Name, "const declarations require an initializer")
		}
		var valueReg Register = nilRegister
		var err errors.PaseratiError
		isValueFunc := false // Flag

		if funcLit, ok := node.Value.(*parser.FunctionLiteral); ok {
			isValueFunc = true
			// --- Handle const f = function g() {} or const f = function() {} ---
			// 1. Pick the destination register (reusing a predefined TDZ register, or
			//    a temp for a spilled binding); define temporarily for recursion.
			closureReg, spilled, spillIdx, updateTable := c.closureBindingDest(node.Name.Value)

			// 2. Compile the function literal body, passing const name as hint.
			funcConstIndex, freeSymbols, err := c.compileFunctionLiteral(funcLit, node.Name.Value)
			if err != nil {
				// Error already added to c.errors by compileFunctionLiteral
				return BadRegister, nil // Return nil error here, main error is tracked
			}
			// 3. Closure register is already set above
			c.emitClosure(closureReg, funcConstIndex, funcLit, freeSymbols)

			// 4. Record the closure register (or store it back to the spill slot).
			c.finalizeClosureBinding(node.Name.Value, closureReg, spilled, spillIdx, updateTable, node.Name.Token.Line)

			// Smart pinning: Don't pin here - register will be pinned when/if captured by inner closure

			// The constant's value (the closure) is now set.
			// We don't need to assign to valueReg anymore for this path.

		} else if arrowFunc, ok := node.Value.(*parser.ArrowFunctionLiteral); ok {
			isValueFunc = true
			// --- Handle const f = () => {} ---
			// 1. Pick the destination register (reusing a predefined TDZ register, or
			//    a temp for a spilled binding); define temporarily for recursion.
			closureReg, spilled, spillIdx, updateTable := c.closureBindingDest(node.Name.Value)

			// 2. Compile the arrow function with const name as the name hint
			funcConstIndex, freeSymbols, err := c.compileArrowFunctionWithName(arrowFunc, node.Name.Value)
			if err != nil {
				return BadRegister, nil
			}
			// 3. Closure register is already set above
			// Create a minimal FunctionLiteral for emitClosure
			var body *parser.BlockStatement
			if blockBody, ok := arrowFunc.Body.(*parser.BlockStatement); ok {
				body = blockBody
			} else {
				body = &parser.BlockStatement{}
			}
			minimalFuncLit := &parser.FunctionLiteral{Token: arrowFunc.Token, Body: body}
			c.emitClosure(closureReg, funcConstIndex, minimalFuncLit, freeSymbols)

			// 4. Record the closure register (or store it back to the spill slot).
			c.finalizeClosureBinding(node.Name.Value, closureReg, spilled, spillIdx, updateTable, node.Name.Token.Line)

		} else if classExpr, ok := node.Value.(*parser.ClassExpression); ok {
			// --- Handle const C = class {} or const C = class D {} ---
			// For anonymous class expressions, infer name from variable binding for .name property
			// but use a prefix to indicate this is inferred (so no inner binding is created)
			// For named class expressions, keep the class's own name
			if classExpr.Name == nil {
				// Anonymous class - set name from variable binding with inferred marker
				classExpr.Name = &parser.Identifier{
					Token: classExpr.Token,
					Value: "__Inferred__" + node.Name.Value,
				}
			}
			// Now compile normally - reuse predefined TDZ register if present (but not for
			// globals/spilled). A spilled binding compiles into a temp and is written back
			// to its slot (mirrors the const other-values path below); reusing the zero-
			// valued Register would target R0 and leave the slot holding the TDZ sentinel.
			csym, _, cfound := c.currentSymbolTable.Resolve(node.Name.Value)
			classSpilled := cfound && csym.IsSpilled
			if cfound && csym.Register != nilRegister && !csym.IsGlobal && !csym.IsSpilled {
				valueReg = csym.Register
			} else {
				valueReg = c.regAlloc.Alloc()
			}
			_, err = c.compileNode(classExpr, valueReg)
			if err != nil {
				return BadRegister, err
			}
			if classSpilled {
				c.emitStoreSpill(csym.SpillIndex, valueReg, node.Name.Token.Line)
				c.regAlloc.Free(valueReg)
				c.currentSymbolTable.InitializeTDZ(node.Name.Value)
				c.trackIfLoopBodyLocal(node.Name.Value) // #132
				continue
			}

		} else if sym, _, found := c.currentSymbolTable.Resolve(node.Name.Value); found && sym.IsSpilled {
			// Predefined as spilled by the block-predefine pass: write the initializer
			// back into that same slot. Reusing the symbol's zero-valued Register would
			// move the value into R0 and leave the slot holding the TDZ sentinel, so
			// later reads/captures would see uninitialized (mirrors the let path).
			tempReg := c.regAlloc.Alloc()
			_, err = c.compileNode(node.Value, tempReg)
			if err != nil {
				return BadRegister, err
			}
			c.emitStoreSpill(sym.SpillIndex, tempReg, node.Name.Token.Line)
			c.regAlloc.Free(tempReg)
			c.currentSymbolTable.InitializeTDZ(node.Name.Value)
			c.trackIfLoopBodyLocal(node.Name.Value) // #132
			continue
		} else {
			// Compile other value types normally
			// Use existing predefined register if present (but not for globals/spilled vars)
			var targetReg Register
			if sym, _, found := c.currentSymbolTable.Resolve(node.Name.Value); found && sym.Register != nilRegister && !sym.IsGlobal && !sym.IsSpilled {
				targetReg = sym.Register
			} else {
				// Allocate for the new variable - DON'T defer free since this may become the variable's permanent register
				targetReg = c.regAlloc.Alloc()
			}
			_, err = c.compileNode(node.Value, targetReg)
			if err != nil {
				return BadRegister, err
			}
			valueReg = targetReg
		}

		// Define symbol ONLY for non-function values.
		// Const function assignments were handled above by UpdateRegister.
		if !isValueFunc {
			// For non-functions, Define associates the name with the final value register.
			// Check if we're in global scope: no enclosing compiler AND no outer symbol table
			// For indirect eval, let/const should be local even at top level
			isGlobalScope := c.enclosing == nil && c.currentSymbolTable.Outer == nil && !c.isIndirectEval
			if isGlobalScope {
				// True global scope: use global variable (const)
				globalIdx := c.GetOrAssignGlobalIndex(c.moduleGlobalKey(node.Name.Value))
				c.emitSetGlobalInit(globalIdx, valueReg, node.Name.Token.Line)
				c.currentSymbolTable.DefineGlobalConst(node.Name.Value, globalIdx)
				// See the identical comment in compileLetStatement's analogous
				// branch above - valueReg is a fresh temp here (never reused
				// for an already-global symbol), its value now lives in the
				// global slot, and leaking it here exhausts the register
				// budget on a module with many top-level const declarations
				// (paserati#426).
				c.regAlloc.Free(valueReg)
			} else {
				// Local scope (function or enclosed block): use local symbol table
				if sym, _, found := c.currentSymbolTable.Resolve(node.Name.Value); found && sym.Register != nilRegister {
					c.emitMove(sym.Register, valueReg, node.Name.Token.Line)
				} else {
					// valueReg becomes the variable's permanent register - don't free it
					c.currentSymbolTable.Define(node.Name.Value, valueReg)
					// Smart pinning: Don't pin here - register will be pinned when/if captured by inner closure
				}
			}
		} else {
			// Function value - check if it should be global
			// For indirect eval, let/const should be local even at top level
			isGlobalScope := c.enclosing == nil && c.currentSymbolTable.Outer == nil && !c.isIndirectEval
			if isGlobalScope {
				// Top-level function: also set as global (const)
				globalIdx := c.GetOrAssignGlobalIndex(c.moduleGlobalKey(node.Name.Value))
				// Get the closure register from the symbol table
				symbolRef, _, found := c.currentSymbolTable.Resolve(node.Name.Value)
				if found && symbolRef.Register != nilRegister {
					c.emitSetGlobalInit(globalIdx, symbolRef.Register, node.Name.Token.Line)
					// Update the symbol to be global const
					c.currentSymbolTable.DefineGlobalConst(node.Name.Value, globalIdx)
					// Smart pinning: Don't pin here - register will be pinned when/if captured by inner closure
					// See the identical comment in compileLetStatement's
					// analogous function-value branch (paserati#426).
					c.regAlloc.Free(symbolRef.Register)
				}
			}
		}
		// Mark TDZ as initialized now that the const declaration has been processed
		c.currentSymbolTable.InitializeTDZ(node.Name.Value)
		c.trackIfLoopBodyLocal(node.Name.Value) // #132
	} // end for declarator
	return BadRegister, nil
}

// isExpressionInTailPosition checks if an expression is in tail position
// Only direct calls, ternary conditionals (with tail branches), and short-circuit operators (with tail RHS) can be in tail position
func (c *Compiler) isExpressionInTailPosition(expr parser.Expression) bool {
	switch e := expr.(type) {
	case *parser.CallExpression:
		return true
	case *parser.TaggedTemplateExpression:
		// Tagged templates are function calls and can be in tail position
		return true
	case *parser.TernaryExpression:
		// Either branch being in tail position allows TCO for that branch
		// (the non-call branch just returns normally)
		return c.isExpressionInTailPosition(e.Consequence) || c.isExpressionInTailPosition(e.Alternative)
	case *parser.InfixExpression:
		// For comma operator, only the rightmost expression is in tail position
		if e.Operator == "," {
			return c.isExpressionInTailPosition(e.Right)
		}
		// For short-circuit operators (&& || ??), RHS may be in tail position
		if e.Operator == "&&" || e.Operator == "||" || e.Operator == "??" {
			return c.isExpressionInTailPosition(e.Right)
		}
		return false
	default:
		return false
	}
}

// nodePropagatesTailPosition reports whether a node compiled in tail position
// leaves its own sub-expressions (or itself) in tail position.
func nodePropagatesTailPosition(node parser.Node) bool {
	switch e := node.(type) {
	case *parser.CallExpression, *parser.TaggedTemplateExpression, *parser.TernaryExpression:
		return true
	case *parser.InfixExpression:
		switch e.Operator {
		case ",", "&&", "||", "??":
			return true
		}
		return false
	case *parser.ReturnStatement:
		return true
	default:
		return false
	}
}

func (c *Compiler) compileReturnStatement(node *parser.ReturnStatement, hint Register) (Register, errors.PaseratiError) {
	if node.ReturnValue != nil {
		// Enable tail position only if the return value can be in tail position
		// (never in an async generator, which awaits the value first)
		asyncGen := c.isAsync && c.isGenerator
		if !asyncGen && c.isExpressionInTailPosition(node.ReturnValue) {
			oldTailPos := c.inTailPosition
			c.inTailPosition = true
			defer func() { c.inTailPosition = oldTailPos }()
		}

		var err errors.PaseratiError
		var returnReg Register
		// Check if the return value is a function literal itself
		if funcLit, ok := node.ReturnValue.(*parser.FunctionLiteral); ok {
			// Compile directly, bypassing the compileNode case for declarations.
			// Pass empty hint as it's an anonymous function expression here.
			funcConstIndex, freeSymbols, err := c.compileFunctionLiteral(funcLit, "")
			if err != nil {
				// Error already added to c.errors by compileFunctionLiteral
				return BadRegister, nil // Return nil error here, main error is tracked
			}
			// Create the closure object
			closureReg := c.regAlloc.Alloc()
			defer c.regAlloc.Free(closureReg)
			c.emitClosure(closureReg, funcConstIndex, funcLit, freeSymbols)
			returnReg = closureReg

		} else {
			// Compile other expression types normally via compileNode
			returnReg = c.regAlloc.Alloc()
			defer c.regAlloc.Free(returnReg)
			_, err = c.compileNode(node.ReturnValue, returnReg)
			if err != nil {
				return BadRegister, err
			}
		}

		// Error check should cover both paths now
		if err != nil {
			// This check might be redundant if errors are handled correctly above,
			// but keep for safety unless proven otherwise.
			return BadRegister, err
		}
		// `return v` in an async generator returns Await(v).
		if asyncGen {
			c.emitOpCode(vm.OpAwait, node.Token.Line)
			c.emitByte(byte(returnReg))
			c.emitByte(byte(returnReg))
		}
		// Clean up any active iterators before returning from within a loop
		for i := len(c.loopContextStack) - 1; i >= 0; i-- {
			ctx := c.loopContextStack[i]
			if ctx.IteratorCleanup != nil && ctx.IteratorCleanup.UsesIteratorProtocol {
				c.emitIteratorCleanup(ctx.IteratorCleanup.IteratorReg, ctx.IteratorCleanup.IsAsync, node.Token.Line)
			}
		}

		// Emit return using the register holding the final value (closure or other expression result)
		// Choose opcode based on whether we're in a finally block or try-with-finally context
		if c.inFinallyBlock || c.tryFinallyDepth > 0 {
			c.emitReturnFinally(returnReg, node.Token.Line)
		} else {
			c.emitReturn(returnReg, node.Token.Line)
		}
		return returnReg, nil // Return the register containing the returned value
	} else {
		// Clean up any active iterators before returning from within a loop
		for i := len(c.loopContextStack) - 1; i >= 0; i-- {
			ctx := c.loopContextStack[i]
			if ctx.IteratorCleanup != nil && ctx.IteratorCleanup.UsesIteratorProtocol {
				c.emitIteratorCleanup(ctx.IteratorCleanup.IteratorReg, ctx.IteratorCleanup.IsAsync, node.Token.Line)
			}
		}

		// Return undefined implicitly using the optimized opcode
		if c.inFinallyBlock || c.tryFinallyDepth > 0 {
			// For finally blocks or try-with-finally contexts, we need to use OpReturnFinally even for undefined returns
			// Allocate a temporary register for undefined
			undefinedReg := c.regAlloc.Alloc()
			defer c.regAlloc.Free(undefinedReg)
			c.emitOpCode(vm.OpLoadUndefined, node.Token.Line)
			c.emitByte(byte(undefinedReg))
			c.emitReturnFinally(undefinedReg, node.Token.Line)
		} else {
			c.emitOpCode(vm.OpReturnUndefined, node.Token.Line)
		}
		// For undefined returns, we could allocate a register with undefined, but for now return BadRegister
		return BadRegister, nil
	}
}

// --- Loop Compilation (Updated) ---

func (c *Compiler) compileWhileStatement(node *parser.WhileStatement, hint Register) (Register, errors.PaseratiError) {
	return c.compileWhileStatementLabeled(node, "", hint)
}

func (c *Compiler) compileWhileStatementLabeled(node *parser.WhileStatement, label string, hint Register) (Register, errors.PaseratiError) {
	line := node.Token.Line

	// Defer-safety: patch any outstanding placeholder jump to a valid anchor on early returns
	var (
		jumpToEndPlaceholderPos = -1
		patchedCondition        = false
	)
	defer func() {
		if jumpToEndPlaceholderPos >= 0 && !patchedCondition {
			c.patchJump(jumpToEndPlaceholderPos)
			patchedCondition = true
		}
	}()

	// Per ECMAScript spec, initialize completion value V = undefined
	c.emitLoadUndefined(hint, line)

	// --- Setup Loop Context ---
	loopStartPos := len(c.chunk.Code) // Position before condition evaluation
	loopContext := &LoopContext{
		Label:                      label,
		LoopStartPos:               loopStartPos,
		ContinueTargetPos:          loopStartPos, // Continue goes back to condition in while
		BreakPlaceholderPosList:    make([]int, 0),
		ContinuePlaceholderPosList: make([]int, 0),
		CompletionReg:              hint, // For break/continue to update via UpdateEmpty
	}
	c.loopContextStack = append(c.loopContextStack, loopContext)
	loopContext.WithDepth, loopContext.WithCount = c.currentFuncWithDepth, c.currentFuncWithCount

	// --- Compile Condition ---
	conditionReg := c.regAlloc.Alloc()
	defer c.regAlloc.Free(conditionReg)
	_, err := c.compileNode(node.Condition, conditionReg)
	if err != nil {
		c.loopContextStack = c.loopContextStack[:len(c.loopContextStack)-1] // Pop context on error
		return BadRegister, NewCompileError(node, "error compiling while condition").CausedBy(err)
	}

	// --- Jump Out If False ---
	jumpToEndPlaceholderPos = c.emitPlaceholderJump(vm.OpJumpIfFalse, conditionReg, line)

	// --- Compile Body ---
	// Per ECMAScript spec, if body produces a value, update V (the completion value in hint)
	// Compile directly with hint so break/continue inside nested try-finally can access
	// the completion value correctly
	_, err = c.compileNode(node.Body, hint)
	if err != nil {
		c.loopContextStack = c.loopContextStack[:len(c.loopContextStack)-1] // Pop context on error
		return BadRegister, NewCompileError(node, "error compiling while body").CausedBy(err)
	}

	// #132: continue must land here, BEFORE closing this iteration's
	// body-declared per-iteration bindings (let/const/class declared directly
	// in the loop body) - otherwise a `continue` would skip the close and the
	// next iteration's closures would end up sharing this iteration's value.
	// (There's no header binding to close for `while` - only for/for-in/for-of
	// have one - so unlike those loops this is the only closing done here.)
	continueLandingPos := len(c.chunk.Code)
	c.emitWithTruncate(loopContext.WithDepth, loopContext.WithCount, line)
	c.closeLoopBodyPerIterationBindings(loopContext, line)

	// --- Jump Back To Start ---
	c.emitBackwardJump(loopStartPos, line)

	// --- Finish Loop ---
	// Patch the initial conditional jump to land here (after the backward jump)
	c.patchJump(jumpToEndPlaceholderPos)
	patchedCondition = true

	// Pop context and patch breaks
	poppedContext := c.loopContextStack[len(c.loopContextStack)-1]
	c.loopContextStack = c.loopContextStack[:len(c.loopContextStack)-1]
	for _, breakPlaceholderPos := range poppedContext.BreakPlaceholderPosList {
		c.patchJump(breakPlaceholderPos) // Patch break jumps to loop end
	}
	c.emitWithTruncate(poppedContext.WithDepth, poppedContext.WithCount, node.Token.Line)

	// --- NEW: Patch continue jumps ---
	// Continue jumps to continueLandingPos (just before the per-iteration close
	// and the jump back to the condition check).
	for _, continuePos := range poppedContext.ContinuePlaceholderPosList {
		c.patchJumpToTarget(continuePos, continueLandingPos)
	}

	// Return completion value (which is undefined if loop never ran, or last body value)
	return hint, nil
}

// predefineForHeadVar pre-declares a `var` bound in a for/for-in/for-of head so
// the name resolves while the condition, update and body are compiled.
//
// It deliberately declares NOTHING when the name already has a hoisted binding
// in this function's scope: `var` is function-scoped, and collectVarDeclarations
// recurses into loop heads, so that binding is what the head must write to. The
// two sites this replaces defined a fresh nilRegister binding in the *current*
// table instead, which shadowed the hoisted one - the store then landed in the
// shadow and a read after the loop saw the still-undefined hoisted register
// (`function f(){ { for (var q of [5]) {} } return q; }` gave undefined). Only
// the true-global branch was right, which is why the same loops worked at script
// top level.
func (c *Compiler) predefineForHeadVar(name string) {
	if _, funcTable := c.findVarInFunctionScope(name); funcTable != nil {
		// Already hoisted - leave it alone so Resolve() finds the hoisted binding.
		return
	}
	if c.enclosing == nil && c.currentSymbolTable.Outer == nil {
		// True global scope: predefine as global so the identifier resolves as a
		// global in the condition/update.
		globalIdx := c.GetOrAssignGlobalIndex(c.moduleGlobalKey(name))
		c.currentSymbolTable.DefineGlobal(name, globalIdx)
		return
	}
	// Nothing hoisted: declare it in this function's scope, not the block's.
	c.varHoistTable().Define(name, nilRegister)
}

func (c *Compiler) compileForStatement(node *parser.ForStatement, hint Register) (Register, errors.PaseratiError) {
	return c.compileForStatementLabeled(node, "", hint)
}

func (c *Compiler) compileForStatementLabeled(node *parser.ForStatement, label string, hint Register) (Register, errors.PaseratiError) {
	defer c.pushLexicalScope(lexicalDeclNames([]parser.Statement{node.Initializer}))()
	// Defer-safety: patch any outstanding placeholder jump to a valid anchor on early returns
	var (
		conditionExitJumpPlaceholderPos = -1
		patchedConditionExit            = false
	)
	defer func() {
		if conditionExitJumpPlaceholderPos != -1 && !patchedConditionExit {
			c.patchJump(conditionExitJumpPlaceholderPos)
			patchedConditionExit = true
		}
	}()
	// Track temporary registers for cleanup
	var tempRegs []Register
	defer func() {
		for _, reg := range tempRegs {
			c.regAlloc.Free(reg)
		}
	}()

	// Per ECMAScript spec, for loops with let/const declarations create a new lexical scope
	// that encompasses the entire loop (initializer, condition, update, and body).
	// This scope is separate from the outer scope, so variables declared with let/const
	// in the initializer shadow outer variables but don't modify them.
	var prevSymbolTable *SymbolTable
	hasLexicalDecl := false
	if node.Initializer != nil {
		_, isLet := node.Initializer.(*parser.LetStatement)
		_, isConst := node.Initializer.(*parser.ConstStatement)
		// For destructuring declarations, check if it's let/const (not var)
		if arrDestr, ok := node.Initializer.(*parser.ArrayDestructuringDeclaration); ok {
			hasLexicalDecl = arrDestr.Token.Type == lexer.LET || arrDestr.Token.Type == lexer.CONST
		} else if objDestr, ok := node.Initializer.(*parser.ObjectDestructuringDeclaration); ok {
			hasLexicalDecl = objDestr.Token.Type == lexer.LET || objDestr.Token.Type == lexer.CONST
		} else {
			hasLexicalDecl = isLet || isConst
		}
	}
	// Track per-iteration binding registers for let/const in for loop init.
	// ECMAScript spec: each iteration gets fresh bindings, so closures capture
	// different values per iteration. We close upvalues at end of each iteration.
	var perIterationRegs []Register
	var perIterationSpills []uint16
	if hasLexicalDecl {
		prevSymbolTable = c.currentSymbolTable
		c.currentSymbolTable = NewEnclosedSymbolTable(c.currentSymbolTable)
	}
	// Ensure we restore the scope when done
	defer func() {
		if prevSymbolTable != nil {
			c.currentSymbolTable = prevSymbolTable
		}
	}()

	// 1. Initializer
	if node.Initializer != nil {
		// If initializer is a var/let/const declaration, predefine its bindings so Resolve() works in condition/update.
		if vs, ok := node.Initializer.(*parser.VarStatement); ok {
			// Prefer explicit declarations if present; otherwise fall back to legacy Name field
			if len(vs.Declarations) > 0 {
				for _, d := range vs.Declarations {
					c.predefineForHeadVar(d.Name.Value)
				}
			} else if vs.Name != nil {
				c.predefineForHeadVar(vs.Name.Value)
			}
		} else if ls, ok := node.Initializer.(*parser.LetStatement); ok {
			// Handle let declarations in for loop
			// Pre-allocate registers and pin them so closures can capture these variables
			// Track registers for per-iteration bindings
			if len(ls.Declarations) > 0 {
				for _, d := range ls.Declarations {
					isGlobalScope := c.enclosing == nil && c.currentSymbolTable.Outer == nil
					if isGlobalScope {
						globalIdx := c.GetOrAssignGlobalIndex(c.moduleGlobalKey(d.Name.Value))
						c.currentSymbolTable.DefineGlobal(d.Name.Value, globalIdx)
					} else {
						reg, ok := c.regAlloc.TryAllocForVariable()
						if ok {
							c.currentSymbolTable.Define(d.Name.Value, reg)
							c.trackLocalName(d.Name.Value, reg)
							c.regAlloc.Pin(reg) // Pin so closures can capture
							perIterationRegs = append(perIterationRegs, reg)
						} else {
							// Spill if no registers available
							spillIdx := c.AllocSpillSlot()
							c.currentSymbolTable.DefineSpilled(d.Name.Value, spillIdx)
							// Note: spilled vars don't need OpCloseUpvalue - they're not captured as upvalues
						}
					}
				}
			} else if ls.Name != nil {
				name := ls.Name.Value
				isGlobalScope := c.enclosing == nil && c.currentSymbolTable.Outer == nil
				if isGlobalScope {
					globalIdx := c.GetOrAssignGlobalIndex(c.moduleGlobalKey(name))
					c.currentSymbolTable.DefineGlobal(name, globalIdx)
				} else {
					reg, ok := c.regAlloc.TryAllocForVariable()
					if ok {
						c.currentSymbolTable.Define(name, reg)
						c.trackLocalName(name, reg)
						c.regAlloc.Pin(reg)
						perIterationRegs = append(perIterationRegs, reg)
					} else {
						spillIdx := c.AllocSpillSlot()
						c.currentSymbolTable.DefineSpilled(name, spillIdx)
					}
				}
			}
		} else if cs, ok := node.Initializer.(*parser.ConstStatement); ok {
			// Handle const declarations in for loop
			// Pre-allocate registers and pin them so closures can capture these variables
			// Track registers for per-iteration bindings
			// NOTE: Use DefineConstTDZ to mark as const so assignment throws TypeError
			if len(cs.Declarations) > 0 {
				for _, d := range cs.Declarations {
					isGlobalScope := c.enclosing == nil && c.currentSymbolTable.Outer == nil
					if isGlobalScope {
						globalIdx := c.GetOrAssignGlobalIndex(c.moduleGlobalKey(d.Name.Value))
						c.currentSymbolTable.DefineGlobalConst(d.Name.Value, globalIdx)
					} else {
						reg, ok := c.regAlloc.TryAllocForVariable()
						if ok {
							c.currentSymbolTable.DefineConstTDZ(d.Name.Value, reg)
							c.trackLocalName(d.Name.Value, reg)
							c.regAlloc.Pin(reg)
							perIterationRegs = append(perIterationRegs, reg)
						} else {
							spillIdx := c.AllocSpillSlot()
							c.currentSymbolTable.DefineConstTDZSpilled(d.Name.Value, spillIdx)
						}
					}
				}
			} else if cs.Name != nil {
				name := cs.Name.Value
				isGlobalScope := c.enclosing == nil && c.currentSymbolTable.Outer == nil
				if isGlobalScope {
					globalIdx := c.GetOrAssignGlobalIndex(c.moduleGlobalKey(name))
					c.currentSymbolTable.DefineGlobalConst(name, globalIdx)
				} else {
					reg, ok := c.regAlloc.TryAllocForVariable()
					if ok {
						c.currentSymbolTable.DefineConstTDZ(name, reg)
						c.trackLocalName(name, reg)
						c.regAlloc.Pin(reg)
						perIterationRegs = append(perIterationRegs, reg)
					} else {
						spillIdx := c.AllocSpillSlot()
						c.currentSymbolTable.DefineConstTDZSpilled(name, spillIdx)
					}
				}
			}
		}
		initReg := c.regAlloc.Alloc()
		tempRegs = append(tempRegs, initReg)
		if _, err := c.compileNode(node.Initializer, initReg); err != nil {
			return BadRegister, err
		}
		// A let/const *pattern* initializer (`for (let {w} = obj; ...)`) binds its
		// names inside the destructuring helpers, so unlike the plain-declarator
		// branches above there is no single register to record at declare time.
		// Collect them once the pattern is bound - they are per-iteration
		// bindings like any other let/const loop variable.
		switch init := node.Initializer.(type) {
		case *parser.ObjectDestructuringDeclaration:
			if !isVarDeclToken(init.Token) {
				regs, spills := c.headPerIterationBindings(init)
				perIterationRegs = append(perIterationRegs, regs...)
				perIterationSpills = append(perIterationSpills, spills...)
			}
		case *parser.ArrayDestructuringDeclaration:
			if !isVarDeclToken(init.Token) {
				regs, spills := c.headPerIterationBindings(init)
				perIterationRegs = append(perIterationRegs, regs...)
				perIterationSpills = append(perIterationSpills, spills...)
			}
		}
	}

	// *** Per-iteration bindings: close upvalues AFTER init but BEFORE first iteration ***
	// ECMAScript spec 13.7.4.8 ForBodyEvaluation:
	//   Step 2: "Perform ? CreatePerIterationEnvironment(perIterationBindings)"
	// This must happen BEFORE the first test, so closures created in init capture
	// the initial values, separate from closures created in test/body/update.
	for _, reg := range perIterationRegs {
		c.emitCloseUpvalue(reg, node.Token.Line)
	}
	for _, spillIdx := range perIterationSpills {
		c.emitCloseUpvalueSpill(spillIdx, node.Token.Line)
	}

	// Per ECMAScript spec, initialize completion value V = undefined
	c.emitLoadUndefined(hint, node.Token.Line)

	// --- Loop Start & Context Setup ---
	loopStartPos := len(c.chunk.Code) // Position before condition check
	loopContext := &LoopContext{
		Label:                      label,
		LoopStartPos:               loopStartPos,
		BreakPlaceholderPosList:    make([]int, 0),
		ContinuePlaceholderPosList: make([]int, 0),
		CompletionReg:              hint, // For break/continue to update via UpdateEmpty
	}
	c.loopContextStack = append(c.loopContextStack, loopContext)
	loopContext.WithDepth, loopContext.WithCount = c.currentFuncWithDepth, c.currentFuncWithCount
	// Scope for body/vars is handled by compileNode for the BlockStatement

	// --- 2. Condition (Optional) ---
	if node.Condition != nil {
		conditionReg := c.regAlloc.Alloc()
		tempRegs = append(tempRegs, conditionReg)
		_, err := c.compileNode(node.Condition, conditionReg)
		if err != nil {
			// Clean up loop context if condition compilation fails
			c.loopContextStack = c.loopContextStack[:len(c.loopContextStack)-1]
			return BadRegister, err
		}
		conditionExitJumpPlaceholderPos = c.emitPlaceholderJump(vm.OpJumpIfFalse, conditionReg, node.Token.Line)
	} // If no condition, it's an infinite loop (handled by break/return)

	// --- 3. Body ---
	// Continue placeholders will be added to loopContext here
	// Per ECMAScript spec, if body produces a value, update V (the completion value in hint)
	// Compile directly with hint so break/continue inside nested try-finally can access
	// the completion value correctly
	_, err := c.compileNode(node.Body, hint)
	if err != nil {
		// Clean up loop context if body compilation fails
		c.loopContextStack = c.loopContextStack[:len(c.loopContextStack)-1]
		return BadRegister, err
	}

	// --- 4. Patch Continues & Compile Update ---

	// *** Patch Continue Jumps ***
	// Patch continue jumps to land here, *before* the update expression
	for _, continuePos := range loopContext.ContinuePlaceholderPosList { // Use context on stack
		c.patchJump(continuePos) // Patch placeholder to jump to current position
	}
	// A continue routed through finally can still have with objects pushed.
	c.emitWithTruncate(loopContext.WithDepth, loopContext.WithCount, node.Token.Line)

	// *** Per-iteration bindings: close upvalues for let/const loop variables ***
	// ECMAScript spec: each iteration gets fresh bindings. This is achieved by
	// closing any upvalues pointing to these registers, so closures capture
	// the value at this iteration. The register keeps its value for the update.
	for _, reg := range perIterationRegs {
		c.emitCloseUpvalue(reg, node.Token.Line)
	}
	for _, spillIdx := range perIterationSpills {
		c.emitCloseUpvalueSpill(spillIdx, node.Token.Line)
	}
	// #132: same treatment for let/const/class declared directly in the loop's
	// own body (as opposed to the header above) - see BodyPerIterationRegs'
	// doc comment on LoopContext.
	c.closeLoopBodyPerIterationBindings(loopContext, node.Token.Line)

	// *** Compile Update Expression (Optional) ***
	if node.Update != nil {
		updateReg := c.regAlloc.Alloc()
		tempRegs = append(tempRegs, updateReg)
		if _, err := c.compileNode(node.Update, updateReg); err != nil {
			// Clean up loop context if update compilation fails
			c.loopContextStack = c.loopContextStack[:len(c.loopContextStack)-1]
			return BadRegister, err
		}
		// Result of update expression is discarded implicitly by not using c.lastReg
	}

	// --- 5. Jump back to Loop Start (before condition) ---
	c.emitBackwardJump(loopStartPos, node.Body.Token.Line) // Use body's line for jump back

	// --- 6. Loop End & Patch Condition/Breaks ---

	// Position *after* the loop (target for breaks/condition exit) is implicitly len(c.chunk.Code)

	// Pop loop context
	poppedContext := c.loopContextStack[len(c.loopContextStack)-1]
	c.loopContextStack = c.loopContextStack[:len(c.loopContextStack)-1]

	// Patch the condition exit jump (if there was a condition)
	// This needs to happen *at* the final position
	if conditionExitJumpPlaceholderPos != -1 {
		c.patchJump(conditionExitJumpPlaceholderPos) // Patch to jump to current position
		patchedConditionExit = true
	}

	// Patch all break jumps
	// This needs to happen *at* the final position
	for _, breakPos := range poppedContext.BreakPlaceholderPosList {
		c.patchJump(breakPos) // Patch to jump to current position
	}
	c.emitWithTruncate(poppedContext.WithDepth, poppedContext.WithCount, node.Token.Line)

	// Return completion value
	return hint, nil
}

// --- New: Break/Continue Compilation ---

func (c *Compiler) compileBreakStatement(node *parser.BreakStatement, hint Register) (Register, errors.PaseratiError) {
	if len(c.loopContextStack) == 0 {
		return BadRegister, NewCompileError(node, "break statement not within a loop")
	}

	var targetContext *LoopContext

	if node.Label != nil {
		// Find the labeled context
		found := false
		for i := len(c.loopContextStack) - 1; i >= 0; i-- {
			if c.loopContextStack[i].Label == node.Label.Value {
				targetContext = c.loopContextStack[i]
				found = true
				break
			}
		}
		if !found {
			return BadRegister, NewCompileError(node, fmt.Sprintf("label '%s' not found", node.Label.Value))
		}
	} else {
		// Get current loop context (top of stack)
		targetContext = c.loopContextStack[len(c.loopContextStack)-1]
	}

	// Check if we need to emit iterator cleanup code before breaking
	if targetContext.IteratorCleanup != nil && targetContext.IteratorCleanup.UsesIteratorProtocol {
		c.emitIteratorCleanup(targetContext.IteratorCleanup.IteratorReg, targetContext.IteratorCleanup.IsAsync, node.Token.Line)
	}

	// Per ECMAScript spec, break has an empty completion value.
	// When break is inside nested structures (like if statements), the current
	// completion value (in hint) may be in a different register than the loop's
	// completion register. We need to copy it before jumping.
	//
	// Special case: When break is inside a with block and has empty completion value
	// (hint == BadRegister), the with statement's UpdateEmpty(C, undefined) must be applied.
	// This means we set the completion register to undefined.
	if targetContext.CompletionReg != BadRegister {
		if c.withBlockDepth > 0 && hint == BadRegister {
			// Inside with block, break has empty completion - UpdateEmpty sets it to undefined
			// Per ECMAScript 13.11.7 step 9: Return Completion(UpdateEmpty(C, undefined))
			c.emitLoadUndefined(targetContext.CompletionReg, node.Token.Line)
		} else if hint != BadRegister && hint != targetContext.CompletionReg {
			// Copy the current completion value to the loop's completion register
			// This handles cases like: do { if (true) { 3; break; } } while (false)
			// where 3 is in the if's hint register but needs to be in the loop's completion register
			c.emitMove(targetContext.CompletionReg, hint, node.Token.Line)
		}
	}

	// Check if we're inside a try-finally block AND the break targets a loop outside it
	// BUT NOT if we're already inside the finally block itself - in that case, just emit direct jump
	if len(c.finallyContextStack) > 0 && !c.inFinallyBlock {
		finallyCtx := c.finallyContextStack[len(c.finallyContextStack)-1]

		// Find the index of the target loop in the stack
		targetLoopIndex := -1
		for i, ctx := range c.loopContextStack {
			if ctx == targetContext {
				targetLoopIndex = i
				break
			}
		}

		// Only jump to finally if the target loop was on the stack BEFORE the finally context was created
		// This means the break would exit the try-finally block
		if targetLoopIndex >= 0 && targetLoopIndex < finallyCtx.LoopStackDepthAtCreation {
			// Break targets a loop outside try-finally: push completion and jump to finally
			opcodePos := len(c.chunk.Code)
			c.emitOpCode(vm.OpPushBreak, node.Token.Line)
			c.emitUint32(0xFFFFFFFF) // Placeholder for target PC offset

			// Add opcode position to loop's break list (will be patched when loop finishes)
			targetContext.BreakPlaceholderPosList = append(targetContext.BreakPlaceholderPosList, opcodePos)

			// Emit jump to finally block
			jumpPos := c.emitPlaceholderJump(vm.OpJump, 0, node.Token.Line)
			finallyCtx.JumpToFinallyPlaceholders = append(finallyCtx.JumpToFinallyPlaceholders, jumpPos)
		} else {
			// Break targets a loop inside try block: emit normal break jump
			placeholderPos := c.emitPlaceholderJump(vm.OpJump, 0, node.Token.Line)
			targetContext.BreakPlaceholderPosList = append(targetContext.BreakPlaceholderPosList, placeholderPos)
		}
	} else {
		// Not in try-finally: emit normal break jump
		placeholderPos := c.emitPlaceholderJump(vm.OpJump, 0, node.Token.Line)
		targetContext.BreakPlaceholderPosList = append(targetContext.BreakPlaceholderPosList, placeholderPos)
	}

	return BadRegister, nil
}

func (c *Compiler) compileEmptyStatement(node *parser.EmptyStatement, hint Register) (Register, errors.PaseratiError) {
	// Empty statements are no-ops - they generate no bytecode
	// This is perfectly valid: if (condition) ; else doSomething();
	return hint, nil
}

func (c *Compiler) compileContinueStatement(node *parser.ContinueStatement, hint Register) (Register, errors.PaseratiError) {
	if len(c.loopContextStack) == 0 {
		return BadRegister, NewCompileError(node, "continue statement not within a loop")
	}

	var targetContext *LoopContext

	if node.Label != nil {
		// Find the labeled context
		found := false
		targetIndex := -1
		for i := len(c.loopContextStack) - 1; i >= 0; i-- {
			if c.loopContextStack[i].Label == node.Label.Value {
				targetContext = c.loopContextStack[i]
				targetIndex = i
				found = true
				break
			}
		}
		if !found {
			return BadRegister, NewCompileError(node, fmt.Sprintf("label '%s' not found", node.Label.Value))
		}

		// Check that the target is actually a loop (continue only works with loops)
		// If this label wraps a nested labeled statement that contains a loop,
		// find the actual loop context deeper in the stack
		if targetContext.ContinueTargetPos == -1 {
			foundLoop := false
			for j := targetIndex + 1; j < len(c.loopContextStack); j++ {
				if c.loopContextStack[j].ContinueTargetPos != -1 {
					targetContext = c.loopContextStack[j]
					foundLoop = true
					break
				}
			}
			if !foundLoop {
				return BadRegister, NewCompileError(node, fmt.Sprintf("continue statement cannot target non-loop label '%s'", node.Label.Value))
			}
		}

		// If continuing to an outer loop, need to close any inner loop iterators
		// Walk from current context backwards to target context
		for i := len(c.loopContextStack) - 1; i > targetIndex; i-- {
			ctx := c.loopContextStack[i]
			if ctx.IteratorCleanup != nil && ctx.IteratorCleanup.UsesIteratorProtocol {
				c.emitIteratorCleanup(ctx.IteratorCleanup.IteratorReg, ctx.IteratorCleanup.IsAsync, node.Token.Line)
			}
		}
	} else {
		// Find the nearest enclosing loop context that supports continue
		// (switch statements push contexts with ContinueTargetPos = -1)
		for i := len(c.loopContextStack) - 1; i >= 0; i-- {
			ctx := c.loopContextStack[i]
			if ctx.ContinueTargetPos != -1 {
				targetContext = ctx
				break
			}
		}
		if targetContext == nil {
			return BadRegister, NewCompileError(node, "continue statement not within a loop")
		}
	}

	// Per ECMAScript spec, continue has an empty completion value.
	// When continue is inside nested structures (like if statements), the current
	// completion value (in hint) may be in a different register than the loop's
	// completion register. We need to copy it before jumping.
	//
	// Special case: When continue is inside a with block and has empty completion value
	// (hint == BadRegister), the with statement's UpdateEmpty(C, undefined) must be applied.
	// This means we set the completion register to undefined.
	if targetContext.CompletionReg != BadRegister {
		if c.withBlockDepth > 0 && hint == BadRegister {
			// Inside with block, continue has empty completion - UpdateEmpty sets it to undefined
			// Per ECMAScript 13.11.7 step 9: Return Completion(UpdateEmpty(C, undefined))
			c.emitLoadUndefined(targetContext.CompletionReg, node.Token.Line)
		} else if hint != BadRegister && hint != targetContext.CompletionReg {
			// Copy the current completion value to the loop's completion register
			// This handles cases like: do { if (true) { 10; continue; } } while (false)
			// where 10 is in the if's hint register but needs to be in the loop's completion register
			c.emitMove(targetContext.CompletionReg, hint, node.Token.Line)
		}
	}

	// Leave the `with` bodies between here and the loop. Routed through a
	// finally, keep those enclosing the try: the finally body still sees them,
	// and the loop's continue landing drops them afterwards.
	if keep := targetContext.WithDepth; c.currentFuncWithDepth > keep {
		if len(c.finallyContextStack) > 0 && !c.inFinallyBlock {
			if fd := c.finallyContextStack[len(c.finallyContextStack)-1].WithDepth; fd > keep {
				keep = fd
			}
		}
		if c.currentFuncWithDepth > keep {
			c.emitTruncateWith(keep, node.Token.Line)
		}
	}

	// Check if we're inside a try-finally block
	// BUT NOT if we're already inside the finally block itself - in that case, just emit direct jump
	if len(c.finallyContextStack) > 0 && !c.inFinallyBlock {
		finallyCtx := c.finallyContextStack[len(c.finallyContextStack)-1]

		// Find which loop index the target context is at
		targetLoopIndex := -1
		for i, ctx := range c.loopContextStack {
			if ctx == targetContext {
				targetLoopIndex = i
				break
			}
		}

		// Only route through finally if the target loop existed BEFORE the try-finally context
		// This means the continue exits the try-finally block
		if targetLoopIndex >= 0 && targetLoopIndex < finallyCtx.LoopStackDepthAtCreation {
			// Continue exits try-finally: push completion and jump to finally
			// Emit: OpPushContinue <placeholder>
			opcodePos := len(c.chunk.Code)
			c.emitOpCode(vm.OpPushContinue, node.Token.Line)
			c.emitUint32(0xFFFFFFFF) // Placeholder for target PC offset

			// Add opcode position to loop's continue list (will be patched when loop finishes)
			targetContext.ContinuePlaceholderPosList = append(targetContext.ContinuePlaceholderPosList, opcodePos)

			// Emit jump to finally block
			jumpPos := c.emitPlaceholderJump(vm.OpJump, 0, node.Token.Line)
			finallyCtx.JumpToFinallyPlaceholders = append(finallyCtx.JumpToFinallyPlaceholders, jumpPos)
		} else {
			// Continue is for a loop inside try block, doesn't exit try-finally
			// Emit normal continue jump (no finally routing needed)
			placeholderPos := c.emitPlaceholderJump(vm.OpJump, 0, node.Token.Line)
			targetContext.ContinuePlaceholderPosList = append(targetContext.ContinuePlaceholderPosList, placeholderPos)
		}
	} else {
		// Not in try-finally: emit normal continue jump
		placeholderPos := c.emitPlaceholderJump(vm.OpJump, 0, node.Token.Line)
		targetContext.ContinuePlaceholderPosList = append(targetContext.ContinuePlaceholderPosList, placeholderPos)
	}

	return BadRegister, nil
}

// --- New: Labeled Statement Compilation ---

func (c *Compiler) compileLabeledStatement(node *parser.LabeledStatement, hint Register) (Register, errors.PaseratiError) {
	// Compile the labeled statement
	// If it's a loop-like statement (while, for, do-while), we need to set the label in the LoopContext

	// For loop statements, we need to temporarily add a label context
	// and then call the normal compilation functions
	switch stmt := node.Statement.(type) {
	case *parser.WhileStatement:
		return c.compileWhileStatementLabeled(stmt, node.Label.Value, hint)
	case *parser.ForStatement:
		return c.compileForStatementLabeled(stmt, node.Label.Value, hint)
	case *parser.DoWhileStatement:
		return c.compileDoWhileStatementLabeled(stmt, node.Label.Value, hint)
	case *parser.ForOfStatement:
		return c.compileForOfStatementLabeled(stmt, node.Label.Value, hint)
	case *parser.ForInStatement:
		return c.compileForInStatementLabeled(stmt, node.Label.Value, hint)
	default:
		// For non-loop statements, we need to create a label context anyway
		// in case there are break statements that refer to this label
		labelContext := &LoopContext{
			Label:                      node.Label.Value,
			LoopStartPos:               -1, // Not applicable for non-loops
			ContinueTargetPos:          -1, // Not applicable for non-loops
			BreakPlaceholderPosList:    make([]int, 0),
			ContinuePlaceholderPosList: make([]int, 0),
			CompletionReg:              BadRegister, // Non-loops don't track completion values
		}
		c.loopContextStack = append(c.loopContextStack, labelContext)
		labelContext.WithDepth, labelContext.WithCount = c.currentFuncWithDepth, c.currentFuncWithCount

		// Compile the statement
		result, err := c.compileNode(node.Statement, hint)

		// Pop the label context and patch any break statements
		c.loopContextStack = c.loopContextStack[:len(c.loopContextStack)-1]
		for _, placeholderPos := range labelContext.BreakPlaceholderPosList {
			c.patchJump(placeholderPos)
		}
		c.emitWithTruncate(labelContext.WithDepth, labelContext.WithCount, node.Token.Line)

		return result, err
	}
}

func (c *Compiler) compileDoWhileStatement(node *parser.DoWhileStatement, hint Register) (Register, errors.PaseratiError) {
	return c.compileDoWhileStatementLabeled(node, "", hint)
}

func (c *Compiler) compileDoWhileStatementLabeled(node *parser.DoWhileStatement, label string, hint Register) (Register, errors.PaseratiError) {
	line := node.Token.Line

	// Track temporary registers for cleanup
	var tempRegs []Register
	defer func() {
		for _, reg := range tempRegs {
			c.regAlloc.Free(reg)
		}
	}()

	// Per ECMAScript spec, initialize completion value V = undefined
	c.emitLoadUndefined(hint, line)

	// 1. Mark Loop Start (before body)
	loopStartPos := len(c.chunk.Code)

	// 2. Setup Loop Context
	loopContext := &LoopContext{
		Label:                      label,
		LoopStartPos:               loopStartPos, // Continue jumps here
		BreakPlaceholderPosList:    make([]int, 0),
		ContinuePlaceholderPosList: make([]int, 0),
		CompletionReg:              hint, // For break/continue to update via UpdateEmpty
	}
	c.loopContextStack = append(c.loopContextStack, loopContext)
	loopContext.WithDepth, loopContext.WithCount = c.currentFuncWithDepth, c.currentFuncWithCount

	// 3. Compile Body (executes at least once)
	// Per ECMAScript spec, if body produces a value, update V (the completion value in hint)
	// Compile directly with hint so break/continue inside nested try-finally can access
	// the completion value correctly
	_, err := c.compileNode(node.Body, hint)
	if err != nil {
		// Pop context if body compilation fails
		c.loopContextStack = c.loopContextStack[:len(c.loopContextStack)-1]
		return BadRegister, NewCompileError(node, "error compiling do-while body").CausedBy(err)
	}

	// 3.5. Patch continue jumps to land here (after body, before condition check)
	// For do-while, continue should jump to the condition check, not back to body start
	for _, continuePos := range loopContext.ContinuePlaceholderPosList {
		c.patchJump(continuePos)
	}
	c.emitWithTruncate(loopContext.WithDepth, loopContext.WithCount, node.Token.Line)

	// #132: close per-iteration bindings for let/const/class declared directly
	// in the loop body, same as for/for-in/for-of/while.
	c.closeLoopBodyPerIterationBindings(loopContext, line)

	// 4. Mark Condition Position (for clarity, not used directly in jump calcs below)
	_ = len(c.chunk.Code) // conditionPos := len(c.chunk.Code)

	// 5. Compile Condition
	conditionReg := c.regAlloc.Alloc()
	tempRegs = append(tempRegs, conditionReg)
	_, err = c.compileNode(node.Condition, conditionReg)
	if err != nil {
		// Pop context if condition compilation fails
		c.loopContextStack = c.loopContextStack[:len(c.loopContextStack)-1]
		return BadRegister, NewCompileError(node, "error compiling do-while condition").CausedBy(err)
	}

	// 6. Conditional Jump back to Loop Start
	// We need OpJumpIfTrue, but we only have OpJumpIfFalse.
	// So, we invert the condition and use OpJumpIfFalse.
	invertedConditionReg := c.regAlloc.Alloc()
	tempRegs = append(tempRegs, invertedConditionReg)
	c.emitNot(invertedConditionReg, conditionReg, line)

	// Now jump back if the *inverted* condition is FALSE (i.e., original was TRUE)
	c.emitJumpToKnownTarget(vm.OpJumpIfFalse, invertedConditionReg, loopStartPos, line)

	// --- 7. Loop End & Patching ---
	// Position after the loop (target for breaks) is implicitly len(c.chunk.Code)

	// 8. Pop loop context
	poppedContext := c.loopContextStack[len(c.loopContextStack)-1]
	c.loopContextStack = c.loopContextStack[:len(c.loopContextStack)-1]

	// 9. Patch Break Jumps
	for _, breakPos := range poppedContext.BreakPlaceholderPosList {
		c.patchJump(breakPos) // Patch break jumps to loop end
	}
	c.emitWithTruncate(poppedContext.WithDepth, poppedContext.WithCount, node.Token.Line)

	// 10. Continue jumps already patched (after body, before condition) in step 3.5

	// Return completion value
	return hint, nil
}

// compileSwitchStatement compiles a switch statement.
//
//	switch (expr) {
//	  case val1: body1; break;
//	  case val2: body2;
//	  default: bodyD; break;
//	}
//
// Compilation strategy:
//  1. Compile switch expression.
//  2. For each case:
//     a. Compile case value.
//     b. Compare with switch expression value (StrictEqual).
//     c. If not equal, jump to the *next* case test (OpJumpIfFalse).
//     d. If equal, execute the case body.
//     e. Handle break: Jumps to the end of the entire switch.
//     f. Implicit fallthrough means after a body (without break), execution continues to the next case test.
//  3. Handle default: If reached (all cases failed), execute default body.
//  4. Patch all jumps.
// predefineCaseLexicals pre-defines the let/const bindings a case clause
// declares (plain and destructuring declarators) as TDZ bindings in the
// switch's CaseBlock scope and returns their names.
func (c *Compiler) predefineCaseLexicals(stmts []parser.Statement) []string {
	var names []string
	define := func(ns []string, isConst bool, line int) {
		for _, name := range ns {
			c.predefineLexicalName(name, isConst, line)
			names = append(names, name)
		}
	}
	for _, stmt := range stmts {
		switch s := stmt.(type) {
		case *parser.LetStatement:
			define(parser.DeclaredNames(s), false, s.Token.Line)
		case *parser.ConstStatement:
			define(parser.DeclaredNames(s), true, s.Token.Line)
		case *parser.ObjectDestructuringDeclaration:
			if s.Token.Type == lexer.LET || s.Token.Type == lexer.CONST {
				define(extractDestructuringVarNames(s), s.Token.Type == lexer.CONST, s.Token.Line)
			}
		case *parser.ArrayDestructuringDeclaration:
			if s.Token.Type == lexer.LET || s.Token.Type == lexer.CONST {
				define(extractArrayDestructuringVarNames(s), s.Token.Type == lexer.CONST, s.Token.Line)
			}
		}
	}
	return names
}

func (c *Compiler) compileSwitchStatement(node *parser.SwitchStatement, hint Register) (Register, errors.PaseratiError) {
	// The CaseBlock is one lexical scope for every clause (see compile_eval_lexical.go).
	var caseStmts []parser.Statement
	for _, cc := range node.Cases {
		if cc.Body != nil {
			caseStmts = append(caseStmts, cc.Body.Statements...)
		}
	}
	defer c.pushLexicalScope(lexicalDeclNames(caseStmts))()
	// Track temporary registers for cleanup
	var tempRegs []Register
	defer func() {
		for _, reg := range tempRegs {
			c.regAlloc.Free(reg)
		}
	}()

	// 1. Compile the expression being switched on
	switchExprReg := c.regAlloc.Alloc()
	// Note: switchExprReg is freed after all comparisons, not via tempRegs
	_, err := c.compileNode(node.Expression, switchExprReg)
	if err != nil {
		c.regAlloc.Free(switchExprReg)
		return BadRegister, err
	}

	// Find the default case (if any)
	defaultCaseIndex := -1
	for i, caseClause := range node.Cases {
		if caseClause.Condition == nil {
			if defaultCaseIndex != -1 {
				c.addError(node, "Multiple default cases in switch statement")
				return BadRegister, nil
			}
			defaultCaseIndex = i
		}
	}

	// Push a context to handle break statements within the switch
	c.pushLoopContext(-1, -1)

	// Track completion value
	completionReg := hint
	if completionReg == BadRegister {
		completionReg = c.regAlloc.Alloc()
		tempRegs = append(tempRegs, completionReg)
	}
	c.emitLoadUndefined(completionReg, 0)

	// Set the completion register on the loop context so break statements use the correct register
	if loopCtx := c.currentLoopContext(); loopCtx != nil {
		loopCtx.CompletionReg = completionReg
	}

	// === Create lexical scope for switch CaseBlock ===
	// Per ECMAScript spec, the switch CaseBlock creates a single lexical environment
	// that all case clauses share. IMPORTANT: This scope must be created BEFORE
	// evaluating case selectors, so that let/const declarations are hoisted and
	// visible in case selector expressions.
	prevSymbolTable := c.currentSymbolTable
	c.currentSymbolTable = NewEnclosedSymbolTable(prevSymbolTable)

	// Pre-define every let/const declared in a case body as a TDZ binding
	// (uninitialized marker loaded here, on entry to the CaseBlock), since
	// control can jump straight to a later case and skip the declaration.
	var caseLexicals [][]string
	for _, caseClause := range node.Cases {
		var names []string
		if caseClause.Body != nil {
			names = c.predefineCaseLexicals(caseClause.Body.Statements)
		}
		caseLexicals = append(caseLexicals, names)
	}

	// === PHASE 1: Emit all case comparisons ===
	// Each comparison jumps to the corresponding body if matched.
	// If no match, falls through to the next comparison.
	// After all comparisons, jump to default body (if exists) or end.
	jumpToBodyPlaceholders := make([]int, len(node.Cases))

	for i, caseClause := range node.Cases {
		if caseClause.Condition == nil {
			// Default case: no comparison, will be handled after all comparisons
			continue
		}

		caseLine := caseClause.Token.Line

		// Compile the case condition
		caseCondReg := c.regAlloc.Alloc()
		_, err := c.compileNode(caseClause.Condition, caseCondReg)
		if err != nil {
			c.regAlloc.Free(caseCondReg)
			return BadRegister, err
		}

		// Compare switch expression value with case condition value
		matchReg := c.regAlloc.Alloc()
		c.emitStrictEqual(matchReg, switchExprReg, caseCondReg, caseLine)

		// Free caseCondReg - no longer needed after comparison
		c.regAlloc.Free(caseCondReg)

		// Pattern: JumpIfFalse to skip the jump-to-body, then unconditional jump to body
		// JumpIfFalse matchReg, +5 (skip the OpJump instruction: 1 byte opcode + 4 bytes offset)
		c.emitOpCode(vm.OpJumpIfFalse, caseLine)
		c.emitByte(byte(matchReg))
		c.emitUint32(5) // Skip the following OpJump (1 byte opcode + 4 bytes offset)

		// Free matchReg - no longer needed after the jump condition
		c.regAlloc.Free(matchReg)

		// If match, jump to the body (placeholder to be patched)
		jumpToBodyPlaceholders[i] = c.emitPlaceholderJump(vm.OpJump, 0, caseLine)
		// If no match (JumpIfFalse taken), continue to the next comparison
	}

	// After all comparisons fail, jump to default body or end
	var jumpToDefaultOrEnd int
	if defaultCaseIndex >= 0 {
		// Jump to default body (will be patched later)
		jumpToDefaultOrEnd = c.emitPlaceholderJump(vm.OpJump, 0, node.Token.Line)
	} else {
		// No default, jump to end (will be patched later)
		jumpToDefaultOrEnd = c.emitPlaceholderJump(vm.OpJump, 0, node.Token.Line)
	}

	// Free switchExprReg - no longer needed after all comparisons
	c.regAlloc.Free(switchExprReg)

	// === PHASE 2: Emit all case bodies in order ===
	// Bodies are emitted in order for natural fall-through.
	// Break statements emit jumps to the end.
	caseBodyPositions := make([]int, len(node.Cases))

	for i, caseClause := range node.Cases {
		caseLine := caseClause.Token.Line

		// Record the body position
		caseBodyPositions[i] = c.currentPosition()

		// Patch the jump from the comparison to this body
		if caseClause.Condition != nil && jumpToBodyPlaceholders[i] != 0 {
			c.patchJump(jumpToBodyPlaceholders[i])
		}

		// Compile the case body statements
		if caseClause.Body != nil && len(caseClause.Body.Statements) > 0 {
			for _, stmt := range caseClause.Body.Statements {
				stmtReg, err := c.compileNode(stmt, completionReg)
				if err != nil {
					return BadRegister, err
				}
				if stmtReg != BadRegister && stmtReg != completionReg {
					c.emitMove(completionReg, stmtReg, caseLine)
				}
			}
		}
		// A later case can be entered without running this one, so its
		// reads of the names declared here need a runtime TDZ check.
		for _, name := range caseLexicals[i] {
			c.currentSymbolTable.MarkTDZ(name)
		}
		// Fall through to the next case body (no jump emitted)
	}

	// Patch the jump to default body or end
	if defaultCaseIndex >= 0 {
		// Patch to jump to default body position (already emitted, so its
		// position is known - patch directly to that target).
		c.patchJumpToTarget(jumpToDefaultOrEnd, caseBodyPositions[defaultCaseIndex])
	} else {
		// Patch to jump to end (current position)
		c.patchJump(jumpToDefaultOrEnd)
	}

	// Patch all break jumps to point here (end of switch)
	loopCtx := c.currentLoopContext()
	if loopCtx != nil {
		for _, breakJumpPos := range loopCtx.BreakPlaceholderPosList {
			c.patchJump(breakJumpPos)
		}
		c.emitWithTruncate(loopCtx.WithDepth, loopCtx.WithCount, node.Token.Line)
	}

	// Restore the previous scope
	c.currentSymbolTable = prevSymbolTable

	c.popLoopContext()

	return completionReg, nil
}

func (c *Compiler) compileForOfStatement(node *parser.ForOfStatement, hint Register) (Register, errors.PaseratiError) {
	return c.compileForOfStatementLabeled(node, "", hint)
}

func (c *Compiler) compileForInStatement(node *parser.ForInStatement, hint Register) (Register, errors.PaseratiError) {
	return c.compileForInStatementLabeled(node, "", hint)
}

func (c *Compiler) compileForInStatementLabeled(node *parser.ForInStatement, label string, hint Register) (Register, errors.PaseratiError) {
	defer c.pushLexicalScope(lexicalDeclNames([]parser.Statement{node.Variable}))()
	// Defer-safety: ensure condition exit is patched
	var (
		conditionExitJumpPos = -1
		patchedConditionExit = false
	)
	defer func() {
		if conditionExitJumpPos >= 0 && !patchedConditionExit {
			c.patchJump(conditionExitJumpPos)
			patchedConditionExit = true
		}
	}()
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
	}
	// Ensure we restore the scope when done
	defer func() {
		if prevSymbolTable != nil {
			c.currentSymbolTable = prevSymbolTable
		}
	}()

	// Predefine var header bindings (top-level as global, function scope as local) so body Resolve works
	if vs, ok := node.Variable.(*parser.VarStatement); ok {
		if len(vs.Declarations) > 0 {
			for _, d := range vs.Declarations {
				c.predefineForHeadVar(d.Name.Value)
			}
		} else if vs.Name != nil {
			c.predefineForHeadVar(vs.Name.Value)
		}
	} else if hasLexicalDecl {
		// Define TDZ bindings for let/const variables BEFORE compiling object expression
		// This ensures closures captured in the object expression see the TDZ state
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

	// 1. Compile the object expression first
	objectReg := c.regAlloc.Alloc()
	tempRegs = append(tempRegs, objectReg)
	_, err := c.compileNode(node.Object, objectReg)
	if err != nil {
		return BadRegister, err
	}

	// 2. Get object keys using OpGetOwnKeys
	keysReg := c.regAlloc.Alloc()
	tempRegs = append(tempRegs, keysReg)
	// The third operand receives whether a Proxy lies on the object's chain,
	// which selects the per-key re-check below.
	proxyChainReg := c.regAlloc.Alloc()
	tempRegs = append(tempRegs, proxyChainReg)
	c.emitOpCode(vm.OpGetOwnKeys, node.Token.Line)
	c.emitByte(byte(keysReg))       // destination register
	c.emitByte(byte(objectReg))     // object register
	c.emitByte(byte(proxyChainReg)) // out: Proxy on the prototype chain

	// 3. Set up iteration variables (mirroring for...of pattern)
	// We need a key index counter and keys array length
	keyIndexReg := c.regAlloc.Alloc()
	tempRegs = append(tempRegs, keyIndexReg)
	lengthReg := c.regAlloc.Alloc()
	tempRegs = append(tempRegs, lengthReg)
	currentKeyReg := c.regAlloc.Alloc()
	tempRegs = append(tempRegs, currentKeyReg)

	// Initialize key index to 0
	c.emitLoadNewConstant(keyIndexReg, vm.Number(0), node.Token.Line)

	// Get length of keys array
	c.emitOpCode(vm.OpGetProp, node.Token.Line)
	c.emitByte(byte(lengthReg)) // destination register
	c.emitByte(byte(keysReg))   // keys array register
	lengthConstIdx := c.chunk.AddConstant(vm.String("length"))
	c.emitUint16(lengthConstIdx) // property name constant index

	// Per ECMAScript spec, initialize completion value V = undefined
	c.emitLoadUndefined(hint, node.Token.Line)

	// --- Loop Start & Context Setup ---
	loopStartPos := len(c.chunk.Code)
	loopContext := &LoopContext{
		Label:                      label,
		LoopStartPos:               loopStartPos,
		BreakPlaceholderPosList:    make([]int, 0),
		ContinuePlaceholderPosList: make([]int, 0),
		CompletionReg:              hint, // For break/continue to update via UpdateEmpty
	}
	c.loopContextStack = append(c.loopContextStack, loopContext)
	loopContext.WithDepth, loopContext.WithCount = c.currentFuncWithDepth, c.currentFuncWithCount

	// 4. Check if keyIndex < length (loop condition)
	conditionReg := c.regAlloc.Alloc()
	tempRegs = append(tempRegs, conditionReg)
	c.emitOpCode(vm.OpLess, node.Token.Line)
	c.emitByte(byte(conditionReg)) // destination
	c.emitByte(byte(keyIndexReg))  // left operand (key index)
	c.emitByte(byte(lengthReg))    // right operand (length)

	// Jump out of loop if condition is false
	conditionExitJumpPos = c.emitPlaceholderJump(vm.OpJumpIfFalse, conditionReg, node.Token.Line)

	// 5. Get current key: keys[keyIndex]
	c.emitOpCode(vm.OpGetIndex, node.Token.Line)
	c.emitByte(byte(currentKeyReg)) // destination
	c.emitByte(byte(keysReg))       // keys array
	c.emitByte(byte(keyIndexReg))   // index

	// 5a. Per ECMAScript spec: check if the property still exists on the object
	// Properties may be deleted during enumeration, and deleted properties should be skipped
	existsReg := c.regAlloc.Alloc()
	tempRegs = append(tempRegs, existsReg)
	// With a Proxy on the chain the check is "still an own property somewhere
	// along the chain" via [[GetOwnProperty]] (OpForInHasKey), as
	// EnumerateObjectProperties does; [[HasProperty]] would run the `has` trap
	// and drop keys only a getPrototypeOf trap supplies. Every other loop takes
	// the OpIn path as before.
	plainCheckJumpPos := c.emitPlaceholderJump(vm.OpJumpIfFalse, proxyChainReg, node.Token.Line)
	c.emitOpCode(vm.OpForInHasKey, node.Token.Line)
	c.emitByte(byte(existsReg))
	c.emitByte(byte(currentKeyReg))
	c.emitByte(byte(objectReg))
	proxySkipJumpPos := c.emitPlaceholderJump(vm.OpJumpIfFalse, existsReg, node.Token.Line)
	loopContext.ContinuePlaceholderPosList = append(loopContext.ContinuePlaceholderPosList, proxySkipJumpPos)
	proxyBodyJumpPos := c.emitPlaceholderJump(vm.OpJump, 0, node.Token.Line)

	c.patchJump(plainCheckJumpPos)
	c.emitOpCode(vm.OpIn, node.Token.Line)
	c.emitByte(byte(existsReg))     // destination (boolean result)
	c.emitByte(byte(currentKeyReg)) // property key
	c.emitByte(byte(objectReg))     // object to check

	// If property doesn't exist, skip to next iteration (continue to increment)
	skipDeletedJumpPos := c.emitPlaceholderJump(vm.OpJumpIfFalse, existsReg, node.Token.Line)
	loopContext.ContinuePlaceholderPosList = append(loopContext.ContinuePlaceholderPosList, skipDeletedJumpPos)
	c.patchJump(proxyBodyJumpPos)

	// 6. Assign current key to loop variable
	// Track per-iteration binding registers for let/const loop variables
	// IMPORTANT: We create a NEW binding here to shadow the TDZ binding, matching for-of behavior
	// This ensures closures captured during object expression evaluation still see the TDZ binding
	var perIterationRegs []Register
	if letStmt, ok := node.Variable.(*parser.LetStatement); ok {
		// Create a NEW binding (shadows the TDZ binding) - matches for-of behavior
		symbol := c.currentSymbolTable.Define(letStmt.Name.Value, c.regAlloc.Alloc())
		c.regAlloc.Pin(symbol.Register) // Pin so closures can capture
		perIterationRegs = append(perIterationRegs, symbol.Register)
		// Store key value in the variable's register
		c.emitMove(symbol.Register, currentKeyReg, node.Token.Line)
	} else if constStmt, ok := node.Variable.(*parser.ConstStatement); ok {
		// Create a NEW const binding (shadows the TDZ binding) - matches for-of behavior
		symbol := c.currentSymbolTable.DefineConst(constStmt.Name.Value, c.regAlloc.Alloc())
		c.regAlloc.Pin(symbol.Register) // Pin so closures can capture
		perIterationRegs = append(perIterationRegs, symbol.Register)
		// Store key value in the variable's register
		c.emitMove(symbol.Register, currentKeyReg, node.Token.Line)
	} else if arrayDestr, ok := node.Variable.(*parser.ArrayDestructuringDeclaration); ok {
		// Array destructuring in for-in loop
		isLexicalBinding := arrayDestr.Token.Type == lexer.LET || arrayDestr.Token.Type == lexer.CONST

		for i, element := range arrayDestr.Elements {
			if element.Target == nil {
				continue
			}

			indexReg := c.regAlloc.Alloc()
			tempRegs = append(tempRegs, indexReg)
			extractedReg := c.regAlloc.Alloc()
			tempRegs = append(tempRegs, extractedReg)

			c.emitLoadNewConstant(indexReg, vm.Number(float64(i)), node.Token.Line)
			c.emitOpCode(vm.OpGetIndex, node.Token.Line)
			c.emitByte(byte(extractedReg))
			c.emitByte(byte(currentKeyReg))
			c.emitByte(byte(indexReg))

			if ident, ok := element.Target.(*parser.Identifier); ok {
				var symbol Symbol
				if isLexicalBinding {
					// Create a NEW binding (shadows the TDZ binding) - matches for-of behavior
					// This ensures closures captured during object expression evaluation still see the TDZ binding
					if arrayDestr.IsConst {
						symbol = c.currentSymbolTable.DefineConst(ident.Value, c.regAlloc.Alloc())
					} else {
						symbol = c.currentSymbolTable.Define(ident.Value, c.regAlloc.Alloc())
					}
					c.regAlloc.Pin(symbol.Register)
					perIterationRegs = append(perIterationRegs, symbol.Register)
				} else {
					// var binding - define normally
					symbol = c.currentSymbolTable.Define(ident.Value, c.regAlloc.Alloc())
				}

				// Handle default value if present
				if element.Default != nil {
					err := c.compileConditionalAssignment(element.Target, extractedReg, element.Default, node.Token.Line)
					if err != nil {
						return BadRegister, err
					}
				} else {
					c.emitMove(symbol.Register, extractedReg, node.Token.Line)
				}
			}
		}
	} else if objDestr, ok := node.Variable.(*parser.ObjectDestructuringDeclaration); ok {
		// Object destructuring in for-in loop
		isLexicalBinding := objDestr.Token.Type == lexer.LET || objDestr.Token.Type == lexer.CONST

		for _, prop := range objDestr.Properties {
			if prop.Target == nil {
				continue
			}

			extractedReg := c.regAlloc.Alloc()
			tempRegs = append(tempRegs, extractedReg)

			// Handle property access (identifier or computed)
			if keyIdent, ok := prop.Key.(*parser.Identifier); ok {
				propConstIdx := c.chunk.AddConstant(vm.String(keyIdent.Value))
				c.emitGetProp(extractedReg, currentKeyReg, propConstIdx, node.Token.Line)
			} else if computed, ok := prop.Key.(*parser.ComputedPropertyName); ok {
				keyReg := c.regAlloc.Alloc()
				tempRegs = append(tempRegs, keyReg)
				_, err := c.compileNode(computed.Expr, keyReg)
				if err != nil {
					return BadRegister, err
				}
				c.emitOpCode(vm.OpGetIndex, node.Token.Line)
				c.emitByte(byte(extractedReg))
				c.emitByte(byte(currentKeyReg))
				c.emitByte(byte(keyReg))
			}

			if ident, ok := prop.Target.(*parser.Identifier); ok {
				var symbol Symbol
				if isLexicalBinding {
					// Create a NEW binding (shadows the TDZ binding) - matches for-of behavior
					// This ensures closures captured during object expression evaluation still see the TDZ binding
					if objDestr.IsConst {
						symbol = c.currentSymbolTable.DefineConst(ident.Value, c.regAlloc.Alloc())
					} else {
						symbol = c.currentSymbolTable.Define(ident.Value, c.regAlloc.Alloc())
					}
					c.regAlloc.Pin(symbol.Register)
					perIterationRegs = append(perIterationRegs, symbol.Register)
				} else {
					// var binding - define normally
					symbol = c.currentSymbolTable.Define(ident.Value, c.regAlloc.Alloc())
				}

				// Handle default value if present
				if prop.Default != nil {
					err := c.compileConditionalAssignment(prop.Target, extractedReg, prop.Default, node.Token.Line)
					if err != nil {
						return BadRegister, err
					}
				} else {
					c.emitMove(symbol.Register, extractedReg, node.Token.Line)
				}
			}
		}
	} else if varStmt, ok := node.Variable.(*parser.VarStatement); ok {
		// Handle 'var k in obj' - assign into the pre-defined binding (global at top-level, local in function)
		if varStmt.Name != nil {
			name := varStmt.Name.Value
			// fmt.Printf("// [ForInAssign] assigning to var %s\n", name)
			// Resolve the pre-defined binding from the header
			symbolRef, _, found := c.currentSymbolTable.Resolve(name)
			if !found {
				// As a fallback, predefine now mirroring regular for behavior
				if c.enclosing == nil {
					idx := c.GetOrAssignGlobalIndex(c.moduleGlobalKey(name))
					c.currentSymbolTable.DefineGlobal(name, idx)
					symbolRef, _, found = c.currentSymbolTable.Resolve(name)
				} else {
					c.currentSymbolTable.Define(name, nilRegister)
					symbolRef, _, found = c.currentSymbolTable.Resolve(name)
				}
			}
			if !found {
				return BadRegister, NewCompileError(varStmt, fmt.Sprintf("internal compiler error: failed to resolve var '%s' in for-in", name))
			}
			if symbolRef.IsGlobal {
				// Update global via OpSetGlobal using the assigned global index
				c.emitSetGlobal(symbolRef.GlobalIndex, currentKeyReg, node.Token.Line)
			} else {
				// Local (function-scoped) var: ensure it has a register then move
				if symbolRef.Register == nilRegister {
					reg := c.regAlloc.Alloc()
					// Smart pinning: Don't pin here - register will be pinned when/if captured by inner closure
					c.currentSymbolTable.UpdateRegister(name, reg)
					symbolRef.Register = reg
				}
				c.emitMove(symbolRef.Register, currentKeyReg, node.Token.Line)
			}
		}
	} else if exprStmt, ok := node.Variable.(*parser.ExpressionStatement); ok {
		// This is an existing variable/pattern being assigned to
		switch target := exprStmt.Expression.(type) {
		case *parser.Identifier:
			// Simple identifier: for (x in obj)
			symbolRef, definingTable, found := c.currentSymbolTable.Resolve(target.Value)
			_, _, isCaller := c.unresolvedCallerBinding(target.Value, found)
			if isCaller || (found && symbolRef.IsCallerLocal && c.callerScopeDesc != nil) {
				// Direct eval code assigning its caller's binding.
				if err := c.compileIdentifierAssignment(target, currentKeyReg, node.Token.Line); err != nil {
					return BadRegister, err
				}
			} else if !found {
				// fmt.Printf("// [ForInAssign] unresolved %s, defining var in outermost scope\n", target.Value)
				// Define a function/global-scoped binding (var semantics)
				// - unless the name already has a global slot, including this module's
				// own not-yet-compiled top-level declaration (see unresolvedGlobalKey),
				// which is assigned in place rather than shadowed (#192). Strict
				// code defines nothing: the store throws if there is no such global.
				if key := c.unresolvedGlobalKey(target.Value); c.chunk.IsStrict || c.enclosing != nil && c.GlobalExists(key) {
					c.emitSetGlobal(c.GetOrAssignGlobalIndex(key), currentKeyReg, node.Token.Line)
				} else if c.enclosing == nil {
					idx := c.GetOrAssignGlobalIndex(c.moduleGlobalKey(target.Value))
					c.currentSymbolTable.DefineGlobal(target.Value, idx)
					c.emitSetGlobal(idx, currentKeyReg, node.Token.Line)
				} else {
					scope := c.currentSymbolTable
					for scope.Outer != nil {
						scope = scope.Outer
					}
					reg := c.regAlloc.Alloc()
					tempRegs = append(tempRegs, reg)
					sym := scope.Define(target.Value, reg)
					// Smart pinning: Don't pin here - register will be pinned when/if captured by inner closure
					c.emitMove(sym.Register, currentKeyReg, node.Token.Line)
				}
			} else {
				// Check if this is a global variable or local register
				if symbolRef.IsGlobal {
					// fmt.Printf("// [ForInAssign] writing global %s\n", target.Value)
					c.emitSetGlobal(symbolRef.GlobalIndex, currentKeyReg, node.Token.Line)
				} else {
					// Store key value in the existing variable's register for local variables
					_ = definingTable
					// fmt.Printf("// [ForInAssign] writing local %s R%d\n", target.Value, symbolRef.Register)
					c.emitMove(symbolRef.Register, currentKeyReg, node.Token.Line)
				}
			}
		case *parser.ArrayLiteral:
			// Array destructuring assignment: for ([x, y] in obj)
			if err := c.compileNestedArrayDestructuring(target, currentKeyReg, node.Token.Line); err != nil {
				return BadRegister, err
			}
		case *parser.ObjectLiteral:
			// Object destructuring assignment: for ({a, b} in obj)
			if err := c.compileNestedObjectDestructuring(target, currentKeyReg, node.Token.Line); err != nil {
				return BadRegister, err
			}
		case *parser.MemberExpression:
			// Member expression: for (obj.x in items) or for (obj[key] in items)
			if err := c.compileAssignmentToMember(target, currentKeyReg, node.Token.Line); err != nil {
				return BadRegister, err
			}
		case *parser.IndexExpression:
			// Index expression: for (arr[idx] in items) or for ([let][1] in items)
			if err := c.compileAssignmentToIndex(target, currentKeyReg, node.Token.Line); err != nil {
				return BadRegister, err
			}
		}
	}

	// 7. Compile loop body
	bodyReg := c.regAlloc.Alloc()
	tempRegs = append(tempRegs, bodyReg)
	resultReg, err := c.compileNode(node.Body, bodyReg)
	if err != nil {
		c.loopContextStack = c.loopContextStack[:len(c.loopContextStack)-1]
		return BadRegister, err
	}
	// If the body produced a value, update completion value V
	if resultReg != BadRegister {
		c.emitMove(hint, resultReg, node.Token.Line)
	}

	// 8. Patch continue jumps to land here (before increment)
	for _, continuePos := range loopContext.ContinuePlaceholderPosList {
		c.patchJump(continuePos)
	}
	c.emitWithTruncate(loopContext.WithDepth, loopContext.WithCount, node.Token.Line)

	// 8a. Per-iteration bindings: close upvalues for let/const loop variables
	// ECMAScript spec: each iteration gets fresh bindings. This ensures closures
	// capture the value at this iteration, not the final value.
	for _, reg := range perIterationRegs {
		c.emitCloseUpvalue(reg, node.Token.Line)
	}
	// #132: same treatment for let/const/class declared directly in the loop's
	// own body (as opposed to the header binding above).
	c.closeLoopBodyPerIterationBindings(loopContext, node.Token.Line)

	// 9. Increment key index
	oneReg := c.regAlloc.Alloc()
	tempRegs = append(tempRegs, oneReg)
	c.emitLoadNewConstant(oneReg, vm.Number(1), node.Token.Line)
	c.emitOpCode(vm.OpAdd, node.Token.Line)
	c.emitByte(byte(keyIndexReg)) // destination (reuse keyIndexReg)
	c.emitByte(byte(keyIndexReg)) // left operand (current key index)
	c.emitByte(byte(oneReg))      // right operand (1)

	// 10. Jump back to loop start
	c.emitBackwardJump(loopStartPos, node.Body.Token.Line)

	// 11. Clean up loop context and patch jumps
	poppedContext := c.loopContextStack[len(c.loopContextStack)-1]
	c.loopContextStack = c.loopContextStack[:len(c.loopContextStack)-1]

	// Patch condition exit jump
	c.patchJump(conditionExitJumpPos)
	patchedConditionExit = true

	// Patch all break jumps
	for _, breakPos := range poppedContext.BreakPlaceholderPosList {
		c.patchJump(breakPos)
	}
	c.emitWithTruncate(poppedContext.WithDepth, poppedContext.WithCount, node.Token.Line)

	// Return completion value
	return hint, nil
}
