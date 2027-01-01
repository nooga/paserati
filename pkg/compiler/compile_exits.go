package compiler

import "github.com/nooga/paserati/pkg/vm"

// Leaving statements early. A break, continue or return leaves try statements
// and for-of loops, from the inside out: it runs their finally blocks and
// closes their iterators. A break or continue has code for each of these steps
// where it stands and enters the finally blocks like subroutines. A return does
// the same if there are only iterators to close. With a finally block around it,
// it leaves everything to the VM, which finds the steps in the exception table.
//
// The code of a step is no longer inside the statements that were left before
// it, so their handlers must not cover it although it is among their code.

// codeRange is the bytecode from start up to end.
type codeRange struct{ start, end int }

// TryContext is a try statement whose try block, or catch block if there is a
// finally, is being compiled.
type TryContext struct {
	// LoopDepth is the number of loop contexts around the statement.
	LoopDepth int
	// KindReg and ValueReg are the completion registers of the finally block,
	// BadRegister if there is none.
	KindReg, ValueReg Register
	// EnterFinally has the positions of the OpEnterFinally to patch.
	EnterFinally []int
	// Left is the code inside the statement that runs after leaving it.
	Left []codeRange
}

func (t *TryContext) hasFinally() bool { return t.KindReg != BadRegister }

// insideFinallyScope reports whether a finally block has to run when the
// function returns here.
func (c *Compiler) insideFinallyScope() bool {
	for _, t := range c.tryContextStack {
		if t.hasFinally() {
			return true
		}
	}
	return false
}

// returnNeedsCleanup reports whether anything runs between evaluating the
// operand of a return statement here and returning.
func (c *Compiler) returnNeedsCleanup() bool {
	for _, loop := range c.loopContextStack {
		if loop.IteratorCleanup != nil {
			return true
		}
	}
	return c.insideFinallyScope()
}

// leaveStatements emits the steps for leaving the statements inside the loop
// context with index target, and that loop's iterator if closeTarget is set.
// With target -1 it leaves all statements. The caller emits the jump or return
// and then calls done.
func (c *Compiler) leaveStatements(target int, closeTarget bool, line int) (done func()) {
	type leaving struct {
		left  *[]codeRange
		start int
	}
	var all []leaving
	leave := func(left *[]codeRange) {
		all = append(all, leaving{left, len(c.chunk.Code)})
	}

	try := len(c.tryContextStack) - 1
	for i := len(c.loopContextStack) - 1; i >= target; i-- {
		for ; try >= 0 && c.tryContextStack[try].LoopDepth > i; try-- {
			t := c.tryContextStack[try]
			if t.hasFinally() {
				t.EnterFinally = append(t.EnterFinally, len(c.chunk.Code))
				c.emitOpCode(vm.OpEnterFinally, line)
				c.emitByte(byte(t.KindReg))
				c.emitByte(byte(t.ValueReg))
				c.emitUint32(0xFFFFFFFF)
			}
			leave(&t.Left)
		}
		if i < 0 || i == target && !closeTarget {
			break
		}
		if it := c.loopContextStack[i].IteratorCleanup; it != nil {
			leave(&it.Left)
			c.emitIteratorCleanup(it.IteratorReg, it.IsAsync, line)
		}
	}

	return func() {
		for _, l := range all {
			*l.left = append(*l.left, codeRange{l.start, len(c.chunk.Code)})
		}
	}
}

// emitLeavingReturn emits a return of reg that first does what is left to do in
// the statements around it.
func (c *Compiler) emitLeavingReturn(reg Register, line int) {
	if c.insideFinallyScope() {
		c.emitOpCode(vm.OpReturnFinally, line)
		c.emitByte(byte(reg))
		return
	}
	done := c.leaveStatements(-1, false, line)
	c.emitReturn(reg, line)
	done()
}

// addHandler adds h to the exception table, for its range without the parts
// in left.
func (c *Compiler) addHandler(h vm.ExceptionHandler, left []codeRange) {
	end := h.TryEnd
	add := func(start, stop int) {
		if start < stop {
			h.TryStart, h.TryEnd = start, stop
			c.chunk.ExceptionTable = append(c.chunk.ExceptionTable, h)
		}
	}
	start := h.TryStart
	for _, r := range left {
		if r.start >= end {
			break
		}
		add(start, r.start)
		start = r.end
	}
	add(start, end)
}

// endIteratorCleanupRegion emits the handler that closes the iterator of a
// destructuring pattern, unless it is done, when the code since tryStart is
// left by a throw or by a generator's return().
func (c *Compiler) endIteratorCleanupRegion(tryStart int, iteratorReg, doneReg Register, line int) {
	tryEnd := len(c.chunk.Code)
	skip := c.emitPlaceholderJump(vm.OpJump, 0, line)

	kindReg, valueReg := c.regAlloc.Alloc(), c.regAlloc.Alloc()
	defer c.regAlloc.Free(kindReg)
	defer c.regAlloc.Free(valueReg)
	c.addHandler(iteratorCleanupHandler(tryStart, tryEnd, len(c.chunk.Code), kindReg, valueReg), nil)

	c.emitOpCode(vm.OpIteratorCleanupAbruptIfNotDone, line)
	c.emitByte(byte(iteratorReg))
	c.emitByte(byte(doneReg))
	c.emitByte(byte(kindReg))
	c.emitByte(byte(valueReg))
	c.emitHandlePending(kindReg, valueReg, line)

	c.patchJump(skip)
}

func iteratorCleanupHandler(tryStart, tryEnd, handlerPC int, kindReg, valueReg Register) vm.ExceptionHandler {
	return vm.ExceptionHandler{
		TryStart:          tryStart,
		TryEnd:            tryEnd,
		HandlerPC:         handlerPC,
		CatchReg:          int(valueReg),
		IsIteratorCleanup: true,
		FinallyReg:        int(kindReg),
	}
}

// emitHandlePending ends a finally block or an iterator cleanup handler.
func (c *Compiler) emitHandlePending(kindReg, valueReg Register, line int) {
	c.emitOpCode(vm.OpHandlePending, line)
	c.emitByte(byte(kindReg))
	c.emitByte(byte(valueReg))
}
