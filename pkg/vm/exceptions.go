package vm

import (
	"fmt"
	"strings"

	"github.com/nooga/paserati/pkg/errors"
	"github.com/nooga/paserati/pkg/source"
)

// --- Exception State ---

// Exception state fields for VM (these will be added to the VM struct in vm.go)
type ExceptionState struct {
	currentException Value // Current thrown exception
	unwinding        bool  // True during exception unwinding
}

// --- Exception Handler Operations ---

// findAllExceptionHandlers searches the exception table for all handlers that cover the given PC
// This is needed for finally blocks which may coexist with catch handlers
func (vm *VM) findAllExceptionHandlers(pc int) []*ExceptionHandler {
	// Safety check: ensure we have frames
	if vm.frameCount == 0 {
		return nil
	}

	frame := &vm.frames[vm.frameCount-1]
	if frame.closure == nil {
		// No closure means no exception table
		return nil
	}

	chunk := frame.closure.Fn.Chunk
	var handlers []*ExceptionHandler

	for i := range chunk.ExceptionTable {
		handler := &chunk.ExceptionTable[i]
		if pc >= handler.TryStart && pc < handler.TryEnd {
			handlers = append(handlers, handler)
		}
	}
	return handlers
}

// findPendingHandler returns the first handler in exception-table order that
// covers pc and is a finally block (or, when includeIterCleanup is set, an
// iterator-cleanup block). It selects the same handler the
// OpReturn/OpReturnUndefined/OpReturnFinally/OpHandlePending sites used to
// pick, but without allocating a slice — this runs on every return, where the
// common case is an empty table.
//
// Not a drop-in for every findAllExceptionHandlers caller: the generator-resume
// path keeps the LAST covering finally and prefers a finally over an earlier
// iterator-cleanup handler, which is not "first match". That site stays on
// findAllExceptionHandlers deliberately.
func (vm *VM) findPendingHandler(pc int, includeIterCleanup bool) *ExceptionHandler {
	if vm.frameCount == 0 {
		return nil
	}
	frame := &vm.frames[vm.frameCount-1]
	if frame.closure == nil {
		return nil
	}
	table := frame.closure.Fn.Chunk.ExceptionTable
	for i := range table {
		h := &table[i]
		if pc >= h.TryStart && pc < h.TryEnd && (h.IsFinally || (includeIterCleanup && h.IsIteratorCleanup)) {
			return h
		}
	}
	return nil
}

// throwException initiates exception unwinding with the given value
func (vm *VM) throwException(value Value) {
	if debugExceptions {
		fmt.Printf("[DEBUG exceptions.go] throwException called, exception=%s, frameCount=%d, unwinding=%v, crossedNative=%v\n",
			value.Inspect(), vm.frameCount, vm.unwinding, vm.unwindingCrossedNative)
	}
	// Avoid double-throwing the same value in a single unwinding sequence
	// EXCEPT when crossing native boundaries (unwindingCrossedNative=true)
	// In that case, this is a legitimate re-throw from native code back into bytecode
	if vm.unwinding && vm.currentException.Is(value) && !vm.unwindingCrossedNative {
		if debugExceptions {
			fmt.Printf("[DEBUG exceptions.go] Duplicate throw of same exception during unwind; ignoring rethrow\n")
		}
		return
	}

	// If we're not already unwinding, this is a fresh throw - capture the throw location
	if !vm.unwinding {
		vm.unwindingCrossedNative = false
		// Capture throw location from current frame before unwinding starts
		if vm.frameCount > 0 {
			vm.lastThrowLine, vm.lastThrowColumn, vm.lastThrowFuncName = vm.getFrameLineAndColumnInfo(&vm.frames[vm.frameCount-1])
			// Capture the file too, not just the line. lastThrowLine is a line
			// in the *throwing* frame's own source, which for a throw inside an
			// imported module is not the entry script - reporting the one
			// without the other made DisplayErrors quote that line number out
			// of the wrong file (#148).
			vm.lastThrowSource = frameSource(&vm.frames[vm.frameCount-1])
		} else {
			vm.lastThrowLine = 1
			vm.lastThrowColumn = 1
			vm.lastThrowFuncName = "<script>"
			vm.lastThrowSource = nil
		}
	}
	// If already unwinding, keep the flag and location (we're re-throwing after native propagation)

	vm.setException(value)
	vm.unwinding = true
	vm.lastThrownException = value

	// If we're inside a finally block (finallyDepth > 0), a new exception thrown
	// here overrides any pending exception from the original try/catch block.
	// Per ECMAScript spec, the new exception takes precedence.
	if vm.finallyDepth > 0 && vm.pendingAction == ActionThrow {
		vm.pendingAction = ActionNone
		vm.pendingValue = Undefined
	}

	// Start unwinding from current frame
	handlerFound := vm.unwindException()
	if debugExceptions {
		fmt.Printf("[DEBUG exceptions.go] unwindException returned %v, frameCount=%d, unwinding=%v\n", handlerFound, vm.frameCount, vm.unwinding)
	}
	if !handlerFound {
		// No handler found - check if we're in a generator prologue
		// Generator prologues suppress uncaught exception printing
		inGeneratorPrologue := false
		if vm.frameCount > 0 && vm.frames[vm.frameCount-1].isGeneratorPrologue {
			inGeneratorPrologue = true
		}

		if !inGeneratorPrologue {
			// Normal case - print uncaught exception
			if debugExceptions {
				fmt.Printf("[DEBUG exceptions.go] No handler found, calling handleUncaughtException\n")
			}
			vm.handleUncaughtException()
		} else {
			// Generator prologue case - don't print, let caller handle it
			if debugExceptions {
				fmt.Printf("[DEBUG exceptions.go] No handler found but in generator prologue, suppressing print\n")
			}
		}
	}
}

var throwCount = 0

// Helper function to get caller information for debugging
func getCallerInfo() string {
	// Simple debug helper - just return a basic identifier
	return "unknown"
}

// unwindException searches for exception handlers in the current and outer frames
// Returns true if a handler was found, false if exception should terminate execution
func (vm *VM) unwindException() bool {
	if debugExceptions {
		fmt.Printf("[DEBUG unwindException] Starting unwind with frameCount=%d, crossedNative=%v\n",
			vm.frameCount, vm.unwindingCrossedNative)
	}
	// A run that is to be stopped ends with the interrupt's error, whatever
	// was thrown, and no handler sees it.
	stopping := false
	if vm.halt.Load() {
		var v Value
		if v, stopping = vm.interruptValue(); stopping {
			vm.setException(v)
		}
	}
	for vm.frameCount > 0 {
		frame := &vm.frames[vm.frameCount-1]
		frameName := "unknown"
		if frame.closure != nil && frame.closure.Fn != nil {
			frameName = frame.closure.Fn.Name
		}

		if debugExceptions {
			fmt.Printf("[DEBUG unwindException] Checking frame %d (%s) at IP %d, isDirectCall=%v, isNativeFrame=%v\n",
				vm.frameCount-1, frameName, frame.ip, frame.isDirectCall, frame.isNativeFrame)
		}

		// Look for handlers covering the current IP FIRST
		// Even in direct call frames (generators/async), we want to handle exceptions within the frame
		// frame.ip is the address of the NEXT instruction (a caller's return
		// address, or just past the throwing op), so look up the byte that
		// belongs to the faulting instruction. Using ip itself attributed a
		// throw by the last instruction before a try to that try.
		lookupPC := frame.ip
		if lookupPC > 0 {
			lookupPC--
		}
		var handlers []*ExceptionHandler
		if !stopping {
			handlers = vm.findAllExceptionHandlers(lookupPC)
		}

		if debugExceptions {
			fmt.Printf("[DEBUG unwindException] Looking for handlers at IP %d, found %d handlers\n", frame.ip, len(handlers))
			for i, h := range handlers {
				fmt.Printf("[DEBUG unwindException]   Handler %d: TryStart=%d, TryEnd=%d, HandlerPC=%d, IsCatch=%v, IsFinally=%v, IsIterCleanup=%v\n",
					i, h.TryStart, h.TryEnd, h.HandlerPC, h.IsCatch, h.IsFinally, h.IsIteratorCleanup)
			}
		}

		for _, handler := range handlers {
			if handler.IsCatch {
				// fmt.Printf("[DEBUG] unwindException: Found catch handler at PC %d\n", handler.HandlerPC)
				// Found a catch handler - execute it
				vm.handleCatchBlock(handler)
				return true
			} else if handler.IsFinally {
				// fmt.Printf("[DEBUG] unwindException: Found finally handler at PC %d\n", handler.HandlerPC)
				// Found a finally handler - execute it and continue unwinding if needed
				vm.handleFinallyBlock(handler)
				// If exception was not cleared (no pending action override), continue unwinding
				if vm.unwinding {
					// fmt.Printf("[DEBUG] unwindException: Still unwinding after finally, continuing\n")
					continue // Continue looking for catch handlers
				} else {
					// fmt.Printf("[DEBUG] unwindException: Finally handled the situation\n")
					return true // Finally handled the situation
				}
			} else if handler.IsIteratorCleanup {
				// Iterator cleanup handler - like finally but ONLY for exceptions
				// This is used by for-of loops to call iterator.return() when exception propagates out
				vm.handleFinallyBlock(handler)
				// Continue unwinding after iterator cleanup - the exception is re-thrown via OpHandlePendingAction
				if vm.unwinding {
					continue
				} else {
					return true
				}
			}
		}

		// No handler found in this frame
		// Check if this is a native boundary (direct call frame or sentinel frame)
		// Direct call frames are created by CallFunctionDirectly or executeUserFunctionSafe
		// Sentinel frames are used for generator.return() and other native-to-bytecode boundaries
		if frame.isDirectCall || frame.isSentinelFrame {
			// Only stop on FIRST PASS (haven't crossed native yet)
			if !vm.unwindingCrossedNative {
				if debugExceptions {
					fmt.Printf("[DEBUG unwindException] Hit native boundary at frame %d (isDirectCall=%v, isSentinel=%v) on FIRST PASS; marking crossed and stopping\n",
						vm.frameCount-1, frame.isDirectCall, frame.isSentinelFrame)
				}
				// Mark that we're crossing into native code
				vm.unwindingCrossedNative = true
				return true // Stop here, let native code handle it
			} else {
				if debugExceptions {
					fmt.Printf("[DEBUG unwindException] Hit native boundary at frame %d on RE-THROW PASS; popping past it\n", vm.frameCount-1)
				}
				// On RE-THROW (already crossed native once), pop past this boundary
				// without stopping again. A native call is represented by either one
				// frame (isDirectCall only - e.g. a generator prologue frame set up by
				// executeGeneratorPrologue) or two (a sentinel frame plus the real
				// closure frame marked isDirectCall right below it - e.g. every call
				// made through executeUserFunctionSafe/executeUserFunctionWithNewTarget/
				// the generator- and async-resume entry points). Only a sentinel frame
				// unambiguously marks the true outer edge of its call region, so only
				// popping past ONE resets the flag - giving the NEXT native boundary up
				// the stack (a different, unrelated native caller) its own independent
				// first chance to stop. Resetting on every isDirectCall frame instead
				// would also reset while still inside a sentinel+isDirectCall pair
				// (after popping the inner one but before reaching its own sentinel),
				// wrongly granting a second "first chance" to a boundary that was
				// already accounted for.
				if frame.isSentinelFrame {
					vm.unwindingCrossedNative = false
				}
			}
		}

		// fmt.Printf("[DEBUG] unwindException: No handler in frame %d, unwinding to caller\n", vm.frameCount-1)
		// No handler in current frame and not a direct call boundary, unwind to caller.
		// Close the frame's open upvalues first, exactly as OpReturn does: a
		// closure created inside this frame that escaped (stored on an outer
		// variable, registered as a callback) still aliases this frame's
		// register slots through them, and the handler frame we resume in -
		// or the next call made from it - reuses those slots straight away.
		// Skipping this made `let x = 1; h = () => x; throw ...` observe
		// whatever the next function call wrote into x's slot.
		if frame.openUpvalues != nil {
			vm.closeFrameUpvalues(frame)
		}
		vm.frameCount--
		// For register-based VM, just decrement frame count
		// Register cleanup is handled by the frame management
	}

	// fmt.Printf("[DEBUG] unwindException: No handler found in any frame\n")
	// No handler found in any frame
	return false
}

// reclaimUnwoundRegisters restores the register-directory invariant after
// unwindException has popped one or more frames to reach a handler.
//
// unwindException's pop loop decrements vm.frameCount without giving back the
// popped frames' register windows (doing it there risks double-counting against
// the ad-hoc reclamation in the native-boundary error paths - see issue #61 /
// the note in truncateFramesTo). Instead, once we've settled on the frame that
// will actually resume bytecode execution, snap vm.regDir's cursor back to the
// top of that frame's window. This only ever *lowers* the cursor (reclaiming
// leaked windows); it never raises it, and it no-ops for frames whose
// registers aren't carved from vm.regDir (sentinel/native).
//
// B4 note: this used to reconstruct the frame's window base via
// `len(vm.registerStack) - cap(frame.registers)`, a pointer-arithmetic trick
// that made sense for one flat backing array but has no equivalent once
// storage is split across many separately-allocated blocks. regSlotBeforePush
// (recorded at push time for exactly this kind of reclamation - see
// checkRegWindowRelease) already carries the same information directly and
// unambiguously, so this is simpler now, not just adapted.
func (vm *VM) reclaimUnwoundRegisters() {
	if vm.frameCount == 0 {
		return
	}
	frame := &vm.frames[vm.frameCount-1]
	if frame.closure == nil || frame.isSentinelFrame || frame.isNativeFrame {
		return
	}
	if len(frame.registers) == 0 {
		return
	}
	windowEnd := registerMark{
		block:  frame.regWindowStart.block,
		offset: frame.regWindowStart.offset + frame.allocatedRegSize,
	}
	cur := vm.regDir.mark()
	if cur.block > windowEnd.block || (cur.block == windowEnd.block && cur.offset > windowEnd.offset) {
		vm.regDir.popTo(windowEnd)
	}
}

// handleCatchBlock transfers control to a catch block
func (vm *VM) handleCatchBlock(handler *ExceptionHandler) {
	frame := &vm.frames[vm.frameCount-1]
	if debugExceptions {
		fmt.Printf("[DEBUG handleCatchBlock] CatchReg=%d, HandlerPC=%d, exception=%s, crossedNative=%v\n",
			handler.CatchReg, handler.HandlerPC, vm.currentException.ToString(), vm.unwindingCrossedNative)
	}

	// Store exception in catch register if specified
	if handler.CatchReg >= 0 && handler.CatchReg < len(frame.registers) {
		frame.registers[handler.CatchReg] = vm.currentException
		if debugExceptions {
			fmt.Printf("[DEBUG handleCatchBlock] Stored exception in register R%d\n", handler.CatchReg)
		}
	}

	// Jump to catch handler
	frame.ip = handler.HandlerPC
	if debugExceptions {
		fmt.Printf("[DEBUG handleCatchBlock] Jumped to catch handler at PC %d\n", handler.HandlerPC)
	}

	// Reclaim register windows of any frames unwindException popped to get here.
	vm.reclaimUnwoundRegisters()

	// Clear exception state
	vm.clearException()
	vm.unwinding = false
	vm.unwindingCrossedNative = false // NEW: Reset flag
	// Only set handlerFound when we're inside a helper function call
	// This allows the helper's caller to know it needs to jump to the handler
	if vm.helperCallDepth > 0 {
		vm.handlerFound = true
	}
}

// settleHelper throws the error of a helper that ran with helperCallDepth
// raised, unless it is in flight already, and says where the run loop goes on.
func (vm *VM) settleHelper(err error) storeOutcome {
	switch {
	case vm.unwinding:
		return storeExit
	case vm.handlerFound:
		vm.handlerFound = false
		return storeReload
	case err == nil:
		return storeContinue
	}
	if excErr, ok := err.(ExceptionError); ok {
		vm.throwException(excErr.GetExceptionValue())
	} else {
		vm.ThrowTypeError(err.Error())
	}
	return vm.afterThrow()
}

// throwIntoBody throws value at the point where the generator or async body in
// the top frame is suspended. Like run, it is not part of the helper call that
// may have led here.
func (vm *VM) throwIntoBody(value Value) {
	helperCallDepth := vm.helperCallDepth
	vm.helperCallDepth = 0
	vm.throwException(value)
	vm.helperCallDepth = helperCallDepth
}

// handleFinallyBlock transfers control to a finally block
func (vm *VM) handleFinallyBlock(handler *ExceptionHandler) {
	frame := &vm.frames[vm.frameCount-1]

	// fmt.Printf("[DEBUG] handleFinallyBlock: Entering finally handler at PC %d\n", handler.HandlerPC)

	// Save current exception state if unwinding
	if vm.unwinding {
		// fmt.Printf("[DEBUG] handleFinallyBlock: Saving exception %s as pending action\n", vm.currentException.ToString())
		// Save the exception for later re-throwing
		vm.pendingAction = ActionThrow
		vm.pendingValue = vm.currentException
		// Temporarily clear unwinding so finally block executes normally
		vm.unwinding = false
		vm.clearException()
		// As in handleCatchBlock: whoever called the helper that threw has to
		// go on in the finally block.
		if vm.helperCallDepth > 0 {
			vm.handlerFound = true
		}
	} else {
		// fmt.Printf("[DEBUG] handleFinallyBlock: Not unwinding, just jumping to finally\n")
	}

	// Jump to finally handler
	frame.ip = handler.HandlerPC
	vm.finallyDepth++

	// Reclaim register windows of any frames unwindException popped to get here.
	vm.reclaimUnwoundRegisters()

	// fmt.Printf("[DEBUG] handleFinallyBlock: Set IP to %d, finallyDepth=%d\n", handler.HandlerPC, vm.finallyDepth)

	// Note: After the finally block executes, the main VM loop will
	// check for pending actions and execute them appropriately.
}

// frameSource returns the source file the frame's bytecode was compiled from,
// or nil when the chunk has none (hand-assembled chunks, host-built functions).
func frameSource(frame *CallFrame) *source.SourceFile {
	if frame == nil || frame.closure == nil || frame.closure.Fn == nil || frame.closure.Fn.Chunk == nil {
		return nil
	}
	return frame.closure.Fn.Chunk.Source
}

// getFrameLineAndColumnInfo extracts the line and column a frame's current
// instruction position maps to (line, functionName) where line is 1 if no
// info is available. The column comes from the chunk's sparse Columns table
// (#153) at whichever offset actually supplied the line - approximate, like
// runtimeError's frame-synthesized column, but real position data beats the
// hardcoded column 1 a fresh throw used to report unconditionally.
func (vm *VM) getFrameLineAndColumnInfo(frame *CallFrame) (int, int, string) {
	if frame == nil || frame.closure == nil || frame.closure.Fn == nil {
		return 1, 1, "<script>"
	}

	fn := frame.closure.Fn
	funcName := fn.Name
	if funcName == "" {
		funcName = "<anonymous>"
	}

	if fn.Chunk == nil {
		return 1, 1, funcName
	}

	chunk := fn.Chunk
	// IP points to the NEXT instruction, error occurred at ip-1
	instructionPos := frame.ip - 1

	lineOffset := -1
	line := 1
	if instructionPos >= 0 && instructionPos < chunk.LineBytes() {
		line, lineOffset = chunk.GetLine(instructionPos), instructionPos
	} else if frame.ip >= 0 && frame.ip < chunk.LineBytes() {
		// Fallback to ip itself if ip-1 is invalid
		line, lineOffset = chunk.GetLine(frame.ip), frame.ip
	} else if chunk.LineBytes() > 0 {
		// Last resort: first line in chunk
		line, lineOffset = chunk.GetLine(0), 0
	}

	column := 0
	if lineOffset >= 0 {
		column = chunk.GetColumn(lineOffset)
	}
	if column == 0 {
		column = 1
	}
	return line, column, funcName
}

// handleUncaughtException handles uncaught exceptions by terminating execution
func (vm *VM) handleUncaughtException() {
	// fmt.Printf("[DEBUG] handleUncaughtException called, exception=%s\n", vm.currentException.ToString())

	// Use the stored throw location (captured in throwException before frames were popped)
	line := vm.lastThrowLine
	funcName := vm.lastThrowFuncName
	column := vm.lastThrowColumn
	if line == 0 {
		line = 1
	}
	if funcName == "" {
		funcName = "<script>"
	}
	if column == 0 {
		column = 1
	}

	// For display, use proper string representation
	var displayStr string
	var stackTrace string
	if vm.currentException.IsObject() {
		// For Error objects, try to get a meaningful representation
		if vm.currentException.Type() == TypeObject {
			obj := vm.currentException.AsPlainObject()

			// Check if this looks like an Error object (has name or message properties)
			// First try to get name and message
			nameVal, hasName := obj.Get("name")
			messageVal, hasMessage := obj.Get("message")

			if hasName || hasMessage {
				// If we have name and/or message, format like Error.prototype.toString()
				var name, message string
				if hasName {
					name = nameVal.ToString()
				} else {
					name = "Error" // Default if no name property
				}
				if hasMessage {
					message = messageVal.ToString()
				}

				// Format the error
				if message == "" {
					displayStr = name
				} else {
					displayStr = name + ": " + message
				}

				// Try to get stack trace from Error object
				stackTrace = vm.errorStackFramesForDisplay(obj)
			} else {
				displayStr = vm.currentException.ToString()
			}
		} else {
			displayStr = vm.currentException.ToString()
		}
	} else {
		displayStr = vm.currentException.ToString()
	}

	// Add the uncaught exception as a runtime error (with stack trace if available)
	// Format: "Uncaught exception: ErrorType: message" with proper location info
	prefix := "Uncaught exception"
	if vm.unhandledRejectionPrefix != "" {
		prefix = vm.unhandledRejectionPrefix
		vm.unhandledRejectionPrefix = ""
	}
	errorMsg := fmt.Sprintf("%s: %s", prefix, displayStr)
	if stackTrace != "" {
		errorMsg += "\n" + stackTrace
	}
	if vm.cancelled.Load() {
		// A builtin aborted by CheckCancelled throws on its way out; the host
		// asked for a cancellation, so report that, the same as the
		// dispatch loop's own check does.
		errorMsg = errCancelled.Error()
	}

	// Create runtime error with actual line and function information
	fileName := "<script>"
	if vm.lastThrowSource != nil {
		fileName = vm.lastThrowSource.DisplayPath()
	}
	runtimeErr := &errors.RuntimeError{
		Position:     errors.Position{Line: line, Column: column, StartPos: 0, EndPos: 0, Source: vm.lastThrowSource},
		Msg:          errorMsg,
		FunctionName: funcName,
		FileName:     fileName,
		Thrown:       vm.currentException,
	}
	vm.errors = append(vm.errors, runtimeErr)

	// Keep unwinding = true so the VM knows to terminate
	// vm.unwinding = false // DON'T clear this - we need it to signal termination
	// Set frameCount to 0 to terminate execution
	vm.frameCount = 0
}

// formatExceptionDisplay converts a thrown exception Value into a human-readable string.
// For Error objects, it extracts name and message properties (matching Error.prototype.toString behavior).
// For non-Error objects, it falls back to ToString().
func (vm *VM) formatExceptionDisplay(exception Value) string {
	if exception.IsObject() && exception.Type() == TypeObject {
		obj := exception.AsPlainObject()
		nameVal, hasName := obj.Get("name")
		messageVal, hasMessage := obj.Get("message")

		if hasName || hasMessage {
			var name, message string
			if hasName {
				name = nameVal.ToString()
			} else {
				name = "Error"
			}
			if hasMessage {
				message = messageVal.ToString()
			}
			if message == "" {
				return name
			}
			return name + ": " + message
		}
	}
	return exception.ToString()
}

// FormatUncaughtCallError formats an error returned from Call/executeUserFunctionSafe
// the same way a genuinely uncaught top-level exception is reported (see
// handleUncaughtException). It exists for host callback dispatch sites - timers,
// nextTick, and anything else invoking JS callbacks with no catching JS context
// above them - that receive the thrown exception as a Go error rather than
// having the VM's own unwind loop print it automatically.
func (vm *VM) FormatUncaughtCallError(err error) string {
	ee, ok := err.(ExceptionError)
	if !ok {
		return "Uncaught exception: " + err.Error()
	}
	exception := ee.GetExceptionValue()
	msg := "Uncaught exception: " + vm.formatExceptionDisplay(exception)
	if exception.IsObject() && exception.Type() == TypeObject {
		if stackTrace := vm.errorStackFramesForDisplay(exception.AsPlainObject()); stackTrace != "" {
			msg += "\n" + stackTrace
		}
	}
	return msg
}

// --- OpThrow Implementation ---

// executeOpThrow implements the OpThrow opcode
// This should be called from the main VM run loop in vm.go
func (vm *VM) executeOpThrow(code []byte, ip *int) {
	// Read register containing exception value
	exceptionReg := code[*ip]
	*ip++

	frame := &vm.frames[vm.frameCount-1]
	if int(exceptionReg) >= len(frame.registers) {
		vm.runtimeError("Invalid register index %d for throw operation", exceptionReg)
		return
	}
	exceptionValue := frame.registers[exceptionReg]

	// fmt.Printf("[DEBUG] executeOpThrow: About to throw exception %s from register R%d\n", exceptionValue.ToString(), exceptionReg)

	if debugExceptions {
		fmt.Printf("[DEBUG executeOpThrow] Throwing exception from R%d value=%s (%s)\n", exceptionReg, exceptionValue.Inspect(), exceptionValue.TypeName())
	}
	// Throw the exception
	vm.throwException(exceptionValue)
}

// --- Stack Trace Support (Phase 4b) ---

// StackFrame represents a single frame in a stack trace
type StackFrame struct {
	FunctionName string
	FileName     string
	Line         int
	Column       int
}

// CaptureStackTrace captures the current call stack and returns it as a formatted string
func (vm *VM) CaptureStackTrace() string {
	return vm.formatStackFrames(vm.getStackFrames())
}

// CaptureStackTraceExcluding captures the current call stack like CaptureStackTrace,
// but - mirroring V8's Error.captureStackTrace(targetObject, constructorOpt) -
// omits the frame for constructorOpt and every frame more recent than it (i.e.
// everything from the top of the stack down through constructorOpt's own call).
// If target is nil, or isn't found on the current stack at all, this behaves
// exactly like CaptureStackTrace.
func (vm *VM) CaptureStackTraceExcluding(target *FunctionObject) string {
	return vm.formatStackFrames(vm.getStackFramesExcluding(target))
}

func (vm *VM) formatStackFrames(frames []StackFrame) string { return formatFrames(frames) }

// formatFrames is formatStackFrames without a VM, for Value.Inspect.
func formatFrames(frames []StackFrame) string {
	if len(frames) == 0 {
		return ""
	}

	var b strings.Builder
	for i, frame := range frames {
		if i > 0 {
			b.WriteByte('\n')
		}
		fmt.Fprintf(&b, "    at %s (%s:%d:%d)", frame.FunctionName, frame.FileName, frame.Line, frame.Column)
	}
	return b.String()
}

// getStackFrames extracts stack frame information from the current VM call stack
func (vm *VM) getStackFrames() []StackFrame {
	return vm.getStackFramesExcluding(nil)
}

// getStackFramesExcluding is getStackFrames, but starts collecting one frame
// further out (older) than the most recent frame whose closure targets
// `target` (see CaptureStackTraceExcluding) - i.e. target's own frame and
// everything more recent than it (called from inside it, or after it but
// before this capture) are omitted. Pass nil to skip nothing. If target
// doesn't actually appear on the current stack, nothing is skipped -
// matching V8, where passing a constructorOpt that was never called leaves
// the trace untouched rather than swallowing it entirely.
func (vm *VM) getStackFramesExcluding(target *FunctionObject) []StackFrame {
	return vm.getStackFramesExcludingLimited(target, -1)
}

// getStackFramesExcludingLimited is getStackFramesExcluding, but stops once
// `limit` frames have been collected (a negative limit means unlimited) -
// letting Error.stackTraceLimit bound the walk itself on a deep call stack,
// rather than walking every live frame just to discard all but the first
// few afterward.
func (vm *VM) getStackFramesExcludingLimited(target *FunctionObject, limit int) []StackFrame {
	startIdx := vm.frameCount - 1
	if target != nil {
		for i := vm.frameCount - 1; i >= 0; i-- {
			f := &vm.frames[i]
			if f.isNativeFrame {
				continue
			}
			if f.closure != nil && f.closure.Fn == target {
				startIdx = i - 1
				break
			}
		}
	}

	var frames []StackFrame

	// Walk through all active frames, starting below target's own frame (if found)
	for i := startIdx; i >= 0; i-- {
		if limit >= 0 && len(frames) >= limit {
			break
		}

		frame := &vm.frames[i]

		// Skip native frames - they don't have meaningful source location info
		if frame.isNativeFrame {
			continue
		}

		if frame.closure != nil && frame.closure.Fn != nil {
			// Reuse the same line/column/name resolution used for thrown
			// runtime errors, rather than the coarser (and in the filename's
			// case, nonsensical - it wrapped the function name, not a path)
			// logic this used to duplicate.
			line, column, funcName := vm.getFrameLineAndColumnInfo(frame)

			fileName := "<script>"
			if src := frameSource(frame); src != nil {
				fileName = src.DisplayPath()
			}

			frames = append(frames, StackFrame{
				FunctionName: funcName,
				FileName:     fileName,
				Line:         line,
				Column:       column,
			})
		}
	}

	return frames
}

// setException records v as the in-flight exception. Presence is tracked by
// hasException rather than by currentException's value, because JS code may
// throw null or undefined (#566).
func (vm *VM) setException(v Value) {
	vm.currentException = v
	vm.hasException = true
}

// clearException forgets the in-flight exception value.
func (vm *VM) clearException() {
	vm.currentException = Null
	vm.hasException = false
}
