package compiler

import (
	"fmt"

	"github.com/nooga/paserati/pkg/errors"
	"github.com/nooga/paserati/pkg/parser"
	"github.com/nooga/paserati/pkg/vm"
)

// --- Exception Handling Compilation ---

// predefineBlockLexicals pre-defines every let/const declared directly in
// stmts (not nested in an inner block) as a TDZ binding in
// c.currentSymbolTable, exactly like the generic *parser.BlockStatement
// predefine pass in compiler.go does via predefineLexicalName. try/catch
// bodies used to reimplement this inline with a plain (non-TDZ) Define and
// no Uninitialized marker, so a forward reference before the real
// declaration line silently read the register's leftover/default value
// instead of throwing "Cannot access '<name>' before initialization" - a
// real, spec-required ReferenceError that block statements, while, and if
// already got right (see #440 TDZ follow-up).
func (c *Compiler) predefineBlockLexicals(stmts []parser.Statement) {
	for _, stmt := range stmts {
		switch s := stmt.(type) {
		case *parser.LetStatement:
			for _, name := range parser.DeclaredNames(s) {
				c.predefineLexicalName(name, false, s.Token.Line)
			}
		case *parser.ConstStatement:
			for _, name := range parser.DeclaredNames(s) {
				c.predefineLexicalName(name, true, s.Token.Line)
			}
		}
	}
}

// compileTryStatement compiles a try/catch/finally statement.
//
//	    try block
//	    jump done          (without finally; else to normal)
//	    catch block
//	normal:
//	    kind = undefined
//	finally:
//	    finally block
//	    handle pending (kind, value)
//	done:
func (c *Compiler) compileTryStatement(node *parser.TryStatement, hint Register) (Register, errors.PaseratiError) {
	line := node.Token.Line
	tryStart := len(c.chunk.Code)
	tryWithDepth, tryWithCount := c.currentFuncWithDepth, c.currentFuncWithCount

	ctx := &TryContext{LoopDepth: len(c.loopContextStack), KindReg: BadRegister, ValueReg: BadRegister}
	if node.FinallyBlock != nil {
		// Allocated before the blocks are compiled, since a throw, return or
		// break anywhere in them writes these registers.
		ctx.KindReg, ctx.ValueReg = c.regAlloc.Alloc(), c.regAlloc.Alloc()
		defer c.regAlloc.Free(ctx.KindReg)
		defer c.regAlloc.Free(ctx.ValueReg)
	}
	tries := len(c.tryContextStack)
	c.tryContextStack = append(c.tryContextStack, ctx)
	defer func() { c.tryContextStack = c.tryContextStack[:tries] }()

	// The statement's value is undefined if the block has none.
	c.emitLoadUndefined(hint, line)

	if node.Body != nil {
		// No tail calls in the try block: its handlers must stay active.
		c.tryDepth++
		err := c.compileTryBlock(node.Body.Statements, nil, hint, line)
		c.tryDepth--
		if err != nil {
			return BadRegister, err
		}
	}

	normalExit := c.emitPlaceholderJump(vm.OpJump, 0, line)
	tryEnd := len(c.chunk.Code)

	if node.CatchClause != nil {
		if !ctx.hasFinally() {
			c.tryContextStack = c.tryContextStack[:tries]
		}
		left := ctx.Left
		catchPC := len(c.chunk.Code)
		c.emitWithTruncate(tryWithDepth, tryWithCount, line)

		catchReg := c.regAlloc.Alloc()
		defer c.regAlloc.Free(catchReg)
		bind := func() errors.PaseratiError { return c.bindCatchParameter(node, catchReg) }
		if err := c.compileTryBlock(node.CatchClause.Body.Statements, bind, hint, line); err != nil {
			return BadRegister, err
		}

		c.addHandler(vm.ExceptionHandler{
			TryStart:   tryStart,
			TryEnd:     tryEnd,
			HandlerPC:  catchPC,
			CatchReg:   int(catchReg),
			IsCatch:    true,
			FinallyReg: -1,
		}, left)
	}

	c.patchJump(normalExit)
	if node.FinallyBlock == nil {
		return hint, nil
	}

	// The finally block is outside the statement: what leaves it only leaves
	// the statements around.
	c.tryContextStack = c.tryContextStack[:tries]
	finallyStart := len(c.chunk.Code)
	c.emitLoadUndefined(ctx.KindReg, line)
	finallyPC := len(c.chunk.Code)
	for _, pos := range ctx.EnterFinally {
		c.patchJumpToTarget(pos, finallyPC)
	}
	c.emitWithTruncate(tryWithDepth, tryWithCount, line)

	// If the finally block completes normally, the statement's value is that of
	// the try or catch block. If it does not, it is the finally block's own,
	// which starts as undefined.
	savedValue := c.regAlloc.Alloc()
	defer c.regAlloc.Free(savedValue)
	c.emitMove(savedValue, hint, line)
	c.emitLoadUndefined(hint, line)
	if _, err := c.compileNode(node.FinallyBlock, hint); err != nil {
		return BadRegister, err
	}
	c.emitMove(hint, savedValue, line)
	c.emitHandlePending(ctx.KindReg, ctx.ValueReg, line)

	// Covers the try and catch blocks, not the finally block itself.
	c.addHandler(vm.ExceptionHandler{
		TryStart:   tryStart,
		TryEnd:     finallyStart,
		HandlerPC:  finallyPC,
		CatchReg:   int(ctx.ValueReg),
		IsFinally:  true,
		FinallyReg: int(ctx.KindReg),
	}, ctx.Left)
	return hint, nil
}

// compileTryBlock compiles the statements of a try or catch block in a scope of
// their own, leaving the block's value in hint. bind, if not nil, defines the
// catch parameter first.
func (c *Compiler) compileTryBlock(stmts []parser.Statement, bind func() errors.PaseratiError, hint Register, line int) errors.PaseratiError {
	outer := c.currentSymbolTable
	c.currentSymbolTable = NewEnclosedSymbolTable(outer)
	defer func() { c.currentSymbolTable = outer }()

	if bind != nil {
		if err := bind(); err != nil {
			return err
		}
	}
	c.predefineBlockLexicals(stmts)
	for _, stmt := range stmts {
		reg, err := c.compileNode(stmt, hint)
		if err != nil {
			return err
		}
		if reg != BadRegister && reg != hint {
			c.emitMove(hint, reg, line)
		}
	}
	return nil
}

// bindCatchParameter defines the parameter of node's catch clause, if it has
// one, for the exception in catchReg.
func (c *Compiler) bindCatchParameter(node *parser.TryStatement, catchReg Register) errors.PaseratiError {
	clause, line := node.CatchClause, node.Token.Line
	if clause.Parameter == nil {
		return nil
	}
	switch param := clause.Parameter.(type) {
	case *parser.Identifier:
		// In strict mode, 'eval' and 'arguments' cannot be used as catch parameter names
		if c.chunk.IsStrict && (param.Value == "eval" || param.Value == "arguments") {
			return NewCompileError(node, fmt.Sprintf("Unexpected %s in strict mode", param.Value))
		}
		c.currentSymbolTable.Define(param.Value, catchReg)
	case *parser.ArrayParameterPattern:
		// Convert ArrayParameterPattern to ArrayDestructuringDeclaration
		decl := &parser.ArrayDestructuringDeclaration{
			Token:    param.Token,
			IsConst:  false, // catch parameters are not const
			Elements: param.Elements,
			Value:    nil, // value already in catchReg
		}
		// Use iterator protocol for array destructuring in catch parameters
		// This is required for ECMAScript compliance - calling Symbol.iterator on the value
		if err := c.compileArrayDestructuringIteratorPath(decl, false, catchReg, line); err != nil {
			return err
		}
	case *parser.ObjectParameterPattern:
		// Convert ObjectParameterPattern to ObjectDestructuringDeclaration
		decl := &parser.ObjectDestructuringDeclaration{
			Token:        param.Token,
			IsConst:      false, // catch parameters are not const
			Properties:   param.Properties,
			RestProperty: param.RestProperty,
			Value:        nil, // value already in catchReg
		}
		if err := c.compileObjectDestructuringDeclarationWithValueReg(decl, false, catchReg, line); err != nil {
			return err
		}
	default:
		return NewCompileError(node, fmt.Sprintf("unexpected catch parameter type: %T", param))
	}
	return nil
}

// compileThrowStatement compiles a throw statement
func (c *Compiler) compileThrowStatement(node *parser.ThrowStatement, hint Register) (Register, errors.PaseratiError) {
	// Compile the expression being thrown
	valueReg := c.regAlloc.Alloc()
	defer c.regAlloc.Free(valueReg)

	if _, err := c.compileNode(node.Value, valueReg); err != nil {
		return BadRegister, err
	}

	// NOTE: We do NOT call iterator cleanup here because we don't know at compile time
	// whether this exception will be caught within the same loop body (e.g., in a try-catch).
	// Per ECMAScript spec, iterator.return() should only be called when an exception
	// propagates OUT of the for-of loop, not when it's caught within the loop body.
	// Iterator cleanup for uncaught exceptions should be handled at the VM level during
	// stack unwinding, or when the iterator is explicitly closed by break/return.

	// Emit OpThrow instruction using the value register directly
	// Note: Previously this moved to R0, but that corrupts function parameters in R0
	c.emitOpCode(vm.OpThrow, node.Token.Line)
	c.emitByte(byte(valueReg))

	return BadRegister, nil
}

// compileDebuggerStatement compiles a debugger statement (no-op at runtime)
func (c *Compiler) compileDebuggerStatement(hint Register) (Register, errors.PaseratiError) {
	// debugger is a no-op at runtime - we just load undefined into the hint register
	if hint == BadRegister {
		hint = c.regAlloc.Alloc()
		defer c.regAlloc.Free(hint)
	}
	c.emitOpCode(vm.OpLoadUndefined, 0)
	c.emitByte(byte(hint))
	return hint, nil
}
