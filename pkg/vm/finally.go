package vm

// A finally block runs with a completion to go on with when it ends: what the
// try statement was left with. It is in two registers of the function that the
// block belongs to, so every active finally block has its own, and a suspended
// generator or async function takes it along. ExceptionHandler.FinallyReg
// holds the kind, a PendingAction, or undefined if the block was entered by
// falling into it. ExceptionHandler.CatchReg holds the thrown or returned
// value, or the address to jump to. Iterator cleanup handlers work the same.

// completion refers to the two registers.
type completion struct {
	kind, value *Value
}

// completionAt returns the completion whose registers are the next operands.
func completionAt(registers []Value, operands []byte) completion {
	return completion{&registers[operands[0]], &registers[operands[1]]}
}

func (c completion) set(action PendingAction, value Value) {
	*c.kind = IntegerValue(int32(action))
	*c.value = value
}

func (c completion) action() PendingAction {
	if c.kind.typ != TypeIntegerNumber {
		return ActionNone
	}
	return PendingAction(c.kind.AsInteger())
}

// enterHandler makes frame go on in a finally block or an iterator cleanup
// handler, with the completion to continue with after it.
func enterHandler(frame *CallFrame, h *ExceptionHandler, action PendingAction, value Value) {
	completion{&frame.registers[h.FinallyReg], &frame.registers[h.CatchReg]}.set(action, value)
	frame.ip = h.HandlerPC
}

// runPendingHandler makes frame, which returns result, go on in the innermost
// finally block or iterator cleanup handler around the instruction before
// frame.ip. It reports whether there is one.
func (vm *VM) runPendingHandler(frame *CallFrame, result Value) bool {
	h := findPendingHandler(frame, frame.ip-1)
	if h == nil {
		return false
	}
	enterHandler(frame, h, ActionReturn, result)
	return true
}

// findPendingHandler returns the innermost finally or iterator cleanup handler
// that covers pc, or nil.
func findPendingHandler(frame *CallFrame, pc int) *ExceptionHandler {
	if frame.closure == nil {
		return nil
	}
	table := frame.closure.Fn.Chunk.ExceptionTable
	for i := range table {
		h := &table[i]
		if pc >= h.TryStart && pc < h.TryEnd && (h.IsFinally || h.IsIteratorCleanup) {
			return h
		}
	}
	return nil
}

// finishReturn pops the top frame, which returns result and has no more
// finally blocks to run. Like OpReturn, which the run loop has inline because
// it is hot. With storeReload the run loop goes on in the caller's frame, with
// storeExit it returns the other two results.
func (vm *VM) finishReturn(result Value) (storeOutcome, InterpretResult, Value) {
	frame := &vm.frames[vm.frameCount-1]
	if frame.openUpvalues != nil {
		vm.closeFrameUpvalues(frame)
	}

	if g := frame.generatorObj; g != nil {
		g.State = GeneratorCompleted
		g.Done = true
		g.ReturnValue = result
		g.Frame = nil
		iterResult := NewObject(vm.ObjectPrototype).AsPlainObject()
		iterResult.SetOwn("value", result)
		iterResult.SetOwn("done", BooleanValue(true))
		result = NewValueFromPlainObject(iterResult)
	}

	target, this := int(frame.targetRegister), frame.thisValue
	construct, direct := frame.isConstructorCall, frame.isDirectCall
	derived := frame.closure != nil && frame.closure.Fn.IsDerivedConstructor

	vm.frameCount--
	if StrictRegWindowChecks {
		vm.checkRegWindowRelease(frame, frame.allocatedRegSize, "finishReturn")
	}
	vm.regDir.popTo(frame.regSlotBeforePush)

	if vm.frameCount == 0 {
		return storeExit, InterpretOK, result
	}

	if construct && !result.IsObject() && !result.IsCallable() {
		// [[Construct]] (10.2.2) steps 9 to 13. The errors are the caller's:
		// the constructor cannot catch them.
		switch {
		case derived && result.Type() != TypeUndefined:
			vm.throwConstructTypeError("Derived constructors may only return object or undefined")
		case derived && this.typ == TypeUninitialized:
			vm.throwConstructReferenceError("Must call super constructor in derived class before returning from derived constructor")
		default:
			result = this
			construct = false // nothing was thrown
		}
		if construct {
			if vm.unwinding {
				return storeExit, InterpretRuntimeError, vm.currentException
			}
			return storeReload, InterpretOK, Undefined
		}
	}

	caller := &vm.frames[vm.frameCount-1]
	if caller.isSentinelFrame {
		if target < len(caller.registers) {
			caller.registers[target] = result
		}
		vm.frameCount--
		return storeExit, InterpretOK, result
	}
	if direct {
		return storeExit, InterpretOK, result
	}
	if target >= len(caller.registers) {
		return storeExit, vm.runtimeError("Internal Error: Invalid target register %d for return value.", target), Undefined
	}
	caller.registers[target] = result
	return storeReload, InterpretOK, result
}

// iteratorCloseAbrupt is IteratorClose (ES 7.4.10) / AsyncIteratorClose
// (7.4.13) for the completion c, a throw or a return, and replaces it if
// closing the iterator fails. In async mode a successful return() call's
// result is handed back for the caller to await (needAwait true) instead of
// being checked here.
func (vm *VM) iteratorCloseAbrupt(iterator Value, async bool, c completion) (awaitVal Value, needAwait bool) {
	awaitVal = Undefined
	if !isObjectLike(iterator) {
		return
	}
	throws := c.action() == ActionThrow

	returnMethod, err := vm.GetProperty(iterator, "return")
	if err == nil {
		if t := returnMethod.Type(); t == TypeUndefined || t == TypeNull {
			return
		}
		var result Value
		result, err = vm.Call(returnMethod, iterator, nil)
		switch {
		case err != nil:
		case async:
			return result, true
		case !throws && !isObjectLike(result):
			err = vm.NewTypeError("Iterator result " + result.Inspect() + " is not an object")
		}
	}
	if err != nil {
		if !throws {
			c.set(ActionThrow, vm.ExceptionValueFromError(err))
		}
		vm.ClearUnwindingState()
	}
	return
}
