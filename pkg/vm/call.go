package vm

import (
	"fmt"
	"unsafe"
)

// ExceptionError is an interface for errors that should be thrown as VM exceptions
type ExceptionError interface {
	error
	GetExceptionValue() Value
}

// exceptionError is a concrete implementation used to propagate VM exceptions
// across native boundaries as Go errors while preserving the original Value.
type exceptionError struct {
	exception Value
}

func (e exceptionError) Error() string {
	return "VM exception"
}

func (e exceptionError) GetExceptionValue() Value {
	return e.exception
}

// stackOverflowExceptionError builds prepareCall's error for "the frame
// limit or the register-directory budget is exhausted" (#407). Real engines
// throw a catchable RangeError("Maximum call stack size exceeded") for this,
// for both ordinary recursive calls and `new`-expression recursion - but
// prepareCall used to return a bare fmt.Errorf that every caller's own
// `err != nil` handling wrapped into a generic Error instead (only the
// `new`-expression path, handled directly inside run()'s own OpNew-family
// switch cases rather than through prepareCall, got this right).
//
// The obvious fix - have prepareCall call vm.ThrowRangeError itself and
// return (false, nil) - is broken: prepareCall is a plain Go function
// reached from deep inside run()'s dispatch (via OpCall and several other
// call sites), and each of those callers' post-prepareCall logic only knows
// how to resume after a same-frame IP change or an escaped direct-call/
// native boundary - not "the unwind popped several plain bytecode frames to
// reach a handler, with nothing native in between", which is exactly what
// happens for ordinary non-tail recursion overflowing deep inside itself.
// Falling into neither branch, execution silently continued with stale
// frame/ip state pointing at an already-popped frame, swallowing the
// exception entirely (confirmed empirically: a script with a try/catch
// around deep recursion produced no output at all, not even the catch
// block's own console.log).
//
// Returning an ExceptionError instead - carrying an already-built RangeError
// Value - lets every existing `if exceptionErr, ok := err.(ExceptionError);
// ok { excVal = exceptionErr.GetExceptionValue() }` call site (there are
// several, one per prepareCall caller) pick it up completely unchanged: the
// value is thrown via that caller's own, already-correct
// vm.throwException(excVal) + frame-reload sequence, the same as for any
// other exception a native call produces. No caller needs to change.
//
// vm.newStackOverflowError() (vm.go, #231) already builds exactly this
// Value by hand rather than via the RangeError constructor - deliberately,
// for the same reason this needed a fix at all: at the point of overflow,
// vm.frames may have no room for the constructor's own frame either. Reused
// here rather than duplicated.
func (vm *VM) stackOverflowExceptionError() error {
	return exceptionError{exception: vm.newStackOverflowError()}
}

// setTailCallHomeObject gives a tail-called callee its [[HomeObject]] for
// super property access (see prepareCall below). Arrow functions read
// their captured [[HomeObject]] (frame.closure.CapturedHomeObject) at use
// time, so the frame's own field is left alone for them.
//
// Kept out of (*VM).run deliberately. Inlined in the OpTailCall and
// OpTailCallMethod cases, these lines grew run's amd64 stack frame by four
// spill slots and cost 28% on a call-free arithmetic loop that never reaches
// them; the dispatch loop's register allocation is the thing being protected.
//
//go:noinline
func setTailCallHomeObject(frame *CallFrame, calleeClosure *ClosureObject, thisVal Value) {
	if calleeClosure.Fn.IsArrowFunction {
		return
	}
	if home := calleeClosure.homeObject(); home.Type() != TypeUndefined && home.Type() != TypeNull {
		frame.homeObject = home
	} else if thisVal.Type() != TypeUndefined && thisVal.Type() != TypeNull {
		frame.homeObject = thisVal
	} else {
		frame.homeObject = Undefined
	}
}

// bindPositionalParams copies positional call arguments into a callee
// frame's registers and spill slots, then - for a variadic callee - builds
// and stores the rest-parameter array, in whichever storage its own
// position resolves to.
//
// paserati#467: a function's named parameters (and its rest parameter, if
// present) are bound left-to-right to registers up through
// calleeFunc.NumRegisterParams, then to spill slots for the remainder -
// see that field's own doc comment on FunctionObject for the exact index
// arithmetic. NumRegisterParams equals the full parameter count for every
// function that fits in registers (the overwhelming majority), so the
// spill branch below is unreachable for them: this is a no-op fast path,
// not a new cost, for ordinary functions.
//
// registers is the callee frame's register window; spillSlots is its
// spill-slot array (nil when NumSpillSlots == 0, i.e. whenever
// NeedsParamSpillSlots() is false). Shared by every call/construct frame-
// setup site that binds parameters this way (prepareCall below, async.go,
// op_spreadnew.go, and OpNew's two "new"-expression blocks in vm.go),
// instead of each repeating this branch inline as they used to - see the
// investigation notes on paserati#467.
//
// This intentionally drops one thing the old, separately-duplicated
// per-site loops used to do: copy positional arguments beyond Arity (for a
// non-variadic call with more arguments than declared parameters) into
// registers past Arity. Nothing ever reads a register by that scheme -
// `arguments` reads from the frame's own args slice, not registers, and no
// symbol is ever bound to those register indices - so those writes were
// dead stores, immediately overwritten by the callee's own compiled
// prologue before anything could observe them.
func bindPositionalParams(calleeFunc *FunctionObject, args []Value, registers []Value, spillSlots []Value) {
	arity := calleeFunc.Arity
	regParams := calleeFunc.NumRegisterParams
	argCount := len(args)

	for i := 0; i < arity; i++ {
		var v Value
		if i < argCount {
			v = args[i]
		} else {
			v = Undefined
		}
		if i < regParams {
			if i < len(registers) {
				registers[i] = v
			}
		} else {
			spillSlots[i-regParams] = v
		}
	}

	if calleeFunc.Variadic {
		extraArgCount := argCount - arity
		var restArray Value

		// extraArgCount is negative when called with fewer arguments than
		// the non-rest parameter count (legal - see the arity-checking
		// comment in prepareCall, paserati#170) - treat that the same as
		// exactly zero extra arguments: an empty rest array. Each call must
		// get a fresh, independently identifiable array (paserati A4) - a
		// shared singleton here would let one call's mutation of its rest
		// array leak into every other call's.
		if extraArgCount <= 0 {
			restArray = NewArray()
		} else {
			restArray = NewArray()
			restArrayObj := restArray.AsArray()
			for i := 0; i < extraArgCount; i++ {
				argIndex := arity + i
				if argIndex < argCount {
					restArrayObj.Append(args[argIndex])
				}
			}
		}

		if arity < regParams {
			if arity < len(registers) {
				registers[arity] = restArray
			}
		} else {
			spillSlots[arity-regParams] = restArray
		}
	}
}

// prepareCall sets up a function call and returns whether the interpreter should switch to the new frame.
// For native functions, it executes immediately and returns false.
// For closures/functions, it sets up the frame and returns true to switch context.
//
// Parameters:
//   - calleeVal: The function/closure to call
//   - thisValue: The 'this' context for the call (use Undefined for regular calls)
//   - args: The arguments to pass (can be a slice view of registers)
//   - destReg: Where to store the result in caller's registers
//   - callerRegisters: The caller's register array
//   - callerIP: The caller's instruction pointer (for error reporting and return)
//
// Returns (shouldSwitchFrame, error)
const debugPrepareCall = false

// inBandThrowResync is what a run-loop call site must do after prepareCall
// (or prepareMethodCall) returned (false, nil).
type inBandThrowResync uint8

const (
	inBandThrowNone   inBandThrowResync = iota // nothing was thrown: keep going
	inBandThrowReload                          // thrown and unwound or caught: reload the top frame and continue
	inBandThrowExit                            // thrown past this run loop: return InterpretRuntimeError
)

// resyncAfterInBandThrow classifies VM state after a prepareCall that
// returned (false, nil). That return also covers the case where prepareCall
// threw a TypeError itself through vm.ThrowTypeError (non-callable callee,
// class constructor without new, revoked proxy) - by then the exception has
// already unwound frames or moved a handler frame's ip, so the caller's
// cached frame/code/ip are stale. OpTailCall and OpTailCallMethod used to
// check only err and shouldSwitch, so they kept running the dead frame and
// its OpReturn unwound the wrong frame: catch skipped, script silently
// halted (paserati#517). Mirrors the checks OpCall makes inline.
//
// wasUnwinding, frameCountBefore and frameIPBefore are sampled just before
// the call; frameIPBefore is the ip the caller's frame holds when nothing
// was thrown.
func (vm *VM) resyncAfterInBandThrow(wasUnwinding bool, frameCountBefore, frameIPBefore int) inBandThrowResync {
	if vm.frameCount == 0 {
		return inBandThrowExit
	}
	if !wasUnwinding && vm.unwinding {
		if vm.unwindingCrossedNative {
			return inBandThrowExit
		}
		return inBandThrowReload
	}
	if vm.handlerFound {
		vm.handlerFound = false
		return inBandThrowReload
	}
	if vm.frameCount != frameCountBefore || vm.frames[vm.frameCount-1].ip != frameIPBefore {
		return inBandThrowReload
	}
	return inBandThrowNone
}

func (vm *VM) prepareCall(calleeVal Value, thisValue Value, args []Value, destReg byte, callerRegisters []Value, callerIP int) (bool, error) {
	if debugPrepareCall {
		fmt.Printf("[CALL] prepareCall: isGenExec=false, frameCount=%d\n", vm.frameCount)
	}
	return vm.prepareCallWithGeneratorMode(calleeVal, thisValue, args, destReg, callerRegisters, callerIP, false, calleeVal)
}

// prepareCallWithGeneratorMode is the main call preparation function.
// originalCallee is the original callee Value for arguments.callee (may differ from calleeVal for TypeFunction converted to closure)
func (vm *VM) prepareCallWithGeneratorMode(calleeVal Value, thisValue Value, args []Value, destReg byte, callerRegisters []Value, callerIP int, isGeneratorExecution bool, originalCallee Value) (bool, error) {
	argCount := len(args)
	currentFrame := &vm.frames[vm.frameCount-1]

	if debugPrepareCall {
		funcName := "unknown"
		if calleeVal.Type() == TypeClosure {
			funcName = calleeVal.AsClosure().Fn.Name
		}
		fmt.Printf("[CALL] prepareCallWithGeneratorMode: func=%s, isGenExec=%v, argCount=%d, frameCount=%d\n", funcName, isGeneratorExecution, argCount, vm.frameCount)
	}

	// fmt.Printf("DEBUG prepareCall: callee=%v, calleeType=%v, this=%v, args=%v\n",
	// 	calleeVal.Inspect(), calleeVal.Type(), thisValue.Inspect(), len(args))

	// Handle Proxy with apply trap
	if calleeVal.Type() == TypeProxy {
		proxy := calleeVal.AsProxy()
		if proxy.Revoked {
			vm.ThrowTypeError("Cannot perform 'apply' on a proxy that has been revoked")
			return false, nil
		}

		// Get the apply trap from handler. GetMethod(handler, "apply") per
		// spec: an inherited trap counts, not just an own one - proxyGetTrap
		// (not a bare handler.AsPlainObject().GetOwn("apply")) for the same
		// reason documented on its own definition. This also drops the
		// `default: throw "Proxy handler is not an object"` the inline
		// switch used to have for any handler.Type() besides TypeObject/
		// TypeDictObject (a Map, Array, RegExp, ... - anything IsObject()
		// besides those two, all legal per the Proxy constructor's own
		// validation): that path disagreed with vm.Call's TypeProxy case
		// (pkg/vm/vm_init.go, backing e.g. Reflect.apply on the same kind
		// of proxy), which has never thrown here and instead silently
		// falls through to "no apply trap" below - matching that instead
		// of inventing a third answer.
		handler := proxy.Handler()
		applyTrap, hasApplyTrap := proxyGetTrap(handler, "apply")

		// Check for apply trap
		if hasApplyTrap && applyTrap.Type() != TypeUndefined && applyTrap.Type() != TypeNull {
			// Validate trap is callable
			if !applyTrap.IsCallable() {
				vm.ThrowTypeError("'apply' on proxy: trap is not a function")
				return false, nil
			}

			// Convert args to array for trap call
			argsArray := NewArray()
			arrObj := argsArray.AsArray()
			for _, arg := range args {
				arrObj.Append(arg)
			}

			// Call handler.apply(target, thisArg, argumentsList)
			trapArgs := []Value{proxy.Target(), thisValue, argsArray}
			result, err := vm.Call(applyTrap, handler, trapArgs)
			if err != nil {
				if ee, ok := err.(ExceptionError); ok {
					vm.throwException(ee.GetExceptionValue())
				} else {
					vm.runtimeError("%s", err.Error())
				}
				return false, nil
			}

			// Store result in destination register
			callerRegisters[destReg] = result
			return false, nil // Don't switch frames, we handled the call
		}

		// No apply trap, delegate to target (call the target as a function)
		return vm.prepareCall(proxy.Target(), thisValue, args, destReg, callerRegisters, callerIP)
	}

	switch calleeVal.Type() {
	case TypeClosure:
		calleeClosure := AsClosure(calleeVal)
		calleeFunc := calleeClosure.Fn

		// Class constructors cannot be called without 'new' (per ECMAScript spec)
		// Skip this check if we're in a constructor call context (e.g., via vm.Construct)
		if calleeFunc.IsClassConstructor && !vm.inConstructorCall {
			constructorName := calleeFunc.Name
			if constructorName == "" {
				constructorName = "anonymous"
			}
			vm.ThrowTypeError(fmt.Sprintf("Class constructor %s cannot be invoked without 'new'", constructorName))
			return false, nil
		}

		// Check if this is an async generator function (both flags set)
		if calleeFunc.IsAsync && calleeFunc.IsGenerator && !isGeneratorExecution {
			// Create an async generator object instead of calling the function
			genVal := NewAsyncGenerator(calleeVal)
			genObj := genVal.AsAsyncGenerator()

			// Store the arguments and 'this' value for when the generator starts
			genObj.Args = make([]Value, len(args))
			copy(genObj.Args, args)
			genObj.This = vm.ordinaryCallBindThis(calleeFunc, thisValue)

			// Execute generator prologue synchronously (parameter initialization)
			// Only execute if prologue hasn't been run yet (state is GeneratorStart)
			if genObj.State == GeneratorStart {
				callerIP = currentFrame.ip
				if debugPrepareCall {
					fmt.Printf("[CALL] About to execute prologue for func=%s, state=%s\n", calleeFunc.Name, genObj.State.String())
				}
				prologueStatus := vm.executeGeneratorPrologue((*GeneratorObject)(genObj))
				if debugPrepareCall {
					fmt.Printf("[CALL] Prologue returned status=%d, state now=%s\n", prologueStatus, genObj.State.String())
				}
				if prologueStatus != InterpretOK {
					// Prologue failed - throw the saved exception fresh (frame.ip already set to handler by throwException)
					vm.throwException(vm.lastThrownException)
					return false, nil // Exception was thrown
				}
				// Prologue succeeded - restore caller IP
				currentFrame.ip = callerIP
			}

			// Set the generator's prototype AFTER prologue execution (per ECMAScript spec 14.4.10).
			// The spec says the generator object is created after FunctionDeclarationInstantiation,
			// which means default parameter expressions can modify .prototype before it's read.
			// Read from closure's Properties first (shadows Fn.Properties), then fall back to Fn.Properties.
			// GetPrototypeWithVM creates the lazily-materialized .prototype
			// (inheriting from %AsyncGeneratorPrototype%) if nothing has read
			// it yet, as the sync generator path below does.
			prototypeVal := calleeClosure.GetPrototypeWithVM(vm)

			// If .prototype is an object, use it as the generator's prototype
			// Otherwise, use the default AsyncGeneratorPrototype
			if prototypeVal.IsObject() && prototypeVal.Type() == TypeObject {
				genObj.Prototype = prototypeVal
			} else {
				genObj.Prototype = vm.AsyncGeneratorPrototype
			}

			callerRegisters[destReg] = genVal
			return false, nil // Don't switch frames
		}

		// Check if this is a generator function (but skip if we're already executing a generator)
		if calleeFunc.IsGenerator && !isGeneratorExecution {
			if debugPrepareCall {
				fmt.Printf("[CALL] Generator detected: func=%s, creating generator object\n", calleeFunc.Name)
			}
			// Create a generator object instead of calling the function
			genVal := NewGenerator(calleeVal)
			genObj := genVal.AsGenerator()

			// Store the arguments and 'this' value for when the generator starts
			// We'll need to pass these when ExecuteGenerator is called
			genObj.Args = make([]Value, len(args))
			copy(genObj.Args, args)
			genObj.This = vm.ordinaryCallBindThis(calleeFunc, thisValue)

			// Execute generator prologue synchronously (parameter initialization)
			// Only execute if prologue hasn't been run yet (state is GeneratorStart)
			if genObj.State == GeneratorStart {
				callerIP = currentFrame.ip
				if debugPrepareCall {
					fmt.Printf("[CALL] About to execute prologue for func=%s, state=%s\n", calleeFunc.Name, genObj.State.String())
				}
				prologueStatus := vm.executeGeneratorPrologue(genObj)
				if debugPrepareCall {
					fmt.Printf("[CALL] Prologue returned status=%d, state now=%s\n", prologueStatus, genObj.State.String())
				}
				if prologueStatus != InterpretOK {
					// Prologue failed - throw the saved exception fresh (frame.ip already set to handler by throwException)
					vm.throwException(vm.lastThrownException)
					return false, nil // Exception was thrown
				}
				// Prologue succeeded - restore caller IP
				currentFrame.ip = callerIP
			}

			// Set the generator's prototype AFTER prologue execution (per ECMAScript spec 14.4.10).
			// The spec says the generator object is created after FunctionDeclarationInstantiation,
			// which means default parameter expressions can modify .prototype before it's read.
			// Use GetPrototypeWithVM which creates the prototype lazily if it doesn't exist.
			prototypeVal := calleeClosure.GetPrototypeWithVM(vm)

			// If .prototype is an object, use it as the generator's prototype
			// Otherwise, use the default GeneratorPrototype
			if prototypeVal.IsObject() && prototypeVal.Type() == TypeObject {
				genObj.Prototype = prototypeVal
			} else {
				genObj.Prototype = vm.GeneratorPrototype
			}

			if debugPrepareCall {
				fmt.Printf("[CALL] Returning generator object for func=%s, state=%s\n", calleeFunc.Name, genObj.State.String())
			}
			callerRegisters[destReg] = genVal
			return false, nil // Don't switch frames
		}

		// Check if this is an async function - wrap execution in a Promise
		// Skip this if we're executing a generator (including async generators)
		if calleeFunc.IsAsync && !isGeneratorExecution {
			// An async arrow function still has a lexical 'this' binding -
			// it must use its captured 'this', not the call site's receiver.
			// This check has to happen here, ahead of the IsArrowFunction
			// branch below, because the async path returns early without
			// ever reaching it (see paserati#199).
			asyncThis := vm.ordinaryCallBindThis(calleeFunc, thisValue)
			if calleeFunc.IsArrowFunction {
				asyncThis = calleeClosure.CapturedThis
			}
			// Create a Promise and start async execution
			promiseVal := vm.executeAsyncFunction(calleeVal, asyncThis, args)
			callerRegisters[destReg] = promiseVal
			return false, nil // Don't switch frames - async execution happens via microtasks
		}

		// Arity checking: real JS never enforces a minimum argument count on an
		// ordinary call, variadic or not - a parameter with no argument supplied
		// is simply bound to undefined. The variadic branch used to throw here
		// when called with fewer arguments than the non-rest parameter count
		// (calleeFunc.Arity), treating it as a hard minimum; it isn't one, any
		// more than it is for a non-variadic function's optional parameters.
		// Missing named parameters are padded with undefined below regardless
		// of variadic-ness, and the rest parameter itself already correctly
		// ends up [] when there's nothing left to collect. See paserati#170.

		// Check frame limit
		if vm.frameCount >= len(vm.frames) {
			currentFrame.ip = callerIP
			return false, vm.stackOverflowExceptionError()
		}

		// Register stack space is checked (and actually reserved) at the real
		// push below, once the frame's other fields are staged - nothing
		// between here and there can invoke user code that would change how
		// much register space is available in the meantime.
		requiredRegs := calleeFunc.RegisterSize

		// Store return IP in current frame
		currentFrame.ip = callerIP

		// Set up new frame
		newFrame := &vm.frames[vm.frameCount]
		newFrame.closure = calleeClosure
		newFrame.ip = 0
		newFrame.targetRegister = destReg
		newFrame.thisCell = nil // see this_cell.go
		// Arrow functions use their captured 'this' (lexical this binding)
		// They ignore the provided thisValue from call/apply/bind
		if calleeFunc.IsArrowFunction {
			newFrame.thisValue = calleeClosure.CapturedThis
		} else {
			// Per ECMAScript spec (OrdinaryCallBindThis):
			// - In strict mode, 'this' is passed as-is (undefined stays undefined)
			// - In sloppy mode, undefined/null 'this' is coerced to the global object
			// - In sloppy mode, primitive 'this' is auto-boxed via ToObject
			newFrame.thisValue = vm.ordinaryCallBindThis(calleeFunc, thisValue)
		}
		// Set [[HomeObject]] for super property access
		// Arrow functions inherit homeObject from their enclosing scope
		if calleeFunc.IsArrowFunction {
			newFrame.homeObject = currentFrame.homeObject
		} else if home := calleeClosure.homeObject(); home.Type() != TypeUndefined && home.Type() != TypeNull {
			// Use the method's HomeObject (set when it is defined on a prototype/object)
			newFrame.homeObject = home
		} else if thisValue.Type() != TypeUndefined && thisValue.Type() != TypeNull {
			// Fall back to thisValue for method calls where HomeObject wasn't explicitly set
			// This is important for static field initializers called as methods on the constructor
			newFrame.homeObject = thisValue
		} else {
			newFrame.homeObject = Undefined
		}
		newFrame.isConstructorCall = false
		newFrame.isDirectCall = false
		newFrame.isSentinelFrame = false // Clear sentinel flag when reusing frame
		newFrame.openUpvalues = nil      // Clear stale open-upvalue list from prior use of this slot
		newFrame.generatorObj = nil      // Clear generator object when reusing frame
		// #133: clear promiseObj too. This path also sets up the frame that
		// drives an async generator's underlying body (called with
		// isGeneratorExecution=true from startGenerator/resumeGenerator), and
		// that frame CAN reach OpAwait (an `async function*` body may itself
		// contain `await`). Every genuine async-function frame sets
		// frame.promiseObj explicitly right after this call
		// (executeAsyncFunctionBody, resumeAsyncFunction), so clearing it
		// here is safe for them - but for every other caller of this frame
		// slot (plain calls, and specifically the generator/async-generator
		// path), leaving a stale pointer from whatever async call last
		// occupied this frame slot means OpAwait misattributes its suspend
		// state to that unrelated, already-in-flight promise instead of
		// staying nil (top-level-await-style draining) or being its own.
		newFrame.promiseObj = nil
		newFrame.argCount = argCount // Store actual argument count for arguments object
		// Arguments handling:
		//
		// Historically we copied args here so OpGetArguments could build the `arguments` object
		// from a stable snapshot. That caused an allocation on *every* call (hot path).
		//
		// Instead, keep a slice view of the caller-provided args. For bytecode-to-bytecode calls,
		// this slice points into the caller's register window, which remains stable for the
		// duration of this callee frame. If/when `arguments` is accessed, NewArguments will
		// allocate as needed.
		newFrame.args = args
		newFrame.argumentsObject = Undefined  // Initialize to Undefined (will be created on first access)
		newFrame.calleeValue = originalCallee // Store original callee for arguments.callee
		newWindow, windowStart, pushMark, ok := vm.regDir.push(requiredRegs)
		if !ok {
			currentFrame.ip = callerIP
			return false, vm.stackOverflowExceptionError()
		}
		newFrame.registers = newWindow
		newFrame.allocatedRegSize = requiredRegs // Track actual allocation for proper cleanup
		newFrame.regSlotBeforePush = pushMark    // B4 invariant: record window start for checkRegWindowRelease
		newFrame.regWindowStart = windowStart // B4 invariant: this window's actual location (may differ from regSlotBeforePush after a block-skip)

		// Allocate spill slots if this function needs them (for register overflow)
		if calleeFunc.Chunk.NumSpillSlots > 0 {
			newFrame.spillSlots = make([]Value, calleeFunc.Chunk.NumSpillSlots)
		} else {
			newFrame.spillSlots = nil
		}

		// Copy arguments to registers (and spill slots, for any parameter
		// beyond the register-bound prefix - paserati#467), then build the
		// rest-parameter array if variadic. See bindPositionalParams below.
		bindPositionalParams(calleeFunc, args, newFrame.registers, newFrame.spillSlots)

		// Initialize named function expression binding if present
		// For named function expressions like: let f = function g() { g(); }
		// The name 'g' should be accessible inside and refer to the closure itself
		if calleeFunc.NameBindingRegister >= 0 && calleeFunc.NameBindingRegister < len(newFrame.registers) {
			newFrame.registers[calleeFunc.NameBindingRegister] = calleeVal
		}

		// Frame is ready, tell interpreter to switch to it
		vm.trimFrameStacks()
		vm.frameCount++
		return true, nil

	case TypeFunction:
		// Convert bare function to closure.
		//
		// IMPORTANT: Do not allocate per call. Hot benchmarks (and real code) can hit this path
		// when a function value is stored/loaded as TypeFunction instead of TypeClosure.
		// Cache a reusable closure wrapper on the FunctionObject.
		funcToCall := AsFunction(calleeVal)
		if funcToCall.cachedClosure == nil {
			funcToCall.cachedClosure = &ClosureObject{
				Fn:       funcToCall,
				Upvalues: nil, // no captured upvalues for TypeFunction call sites
			}
		}
		closureVal := Value{typ: TypeClosure, obj: unsafe.Pointer(funcToCall.cachedClosure)}
		// Pass originalCallee to preserve the original TypeFunction value for arguments.callee
		return vm.prepareCallWithGeneratorMode(closureVal, thisValue, args, destReg, callerRegisters, callerIP, isGeneratorExecution, originalCallee)

	case TypeNativeFunction:
		nativeFunc := AsNativeFunction(calleeVal)

		// Arity checking for native functions: be permissive like JS (missing args become undefined)
		// Only enforce minimum when variadic and declared arity > 0
		// Do not error for 0-arg constructors called without args

		if debugCalls {
			// fmt.Printf("[DEBUG call.go] Calling native function %s, frameCount=%d\n", nativeFunc.Name, vm.frameCount)
		}
		// Set the current 'this' value for native function access and restore after call
		oldThis := vm.currentThis
		vm.currentThis = thisValue
		// Native functions execute immediately in caller's context
		result, err := nativeFunc.Fn(args)
		vm.currentThis = oldThis
		if err == ErrUnwinding {
			// The native saw an exception already in flight (a user valueOf
			// threw inside a helper call): the VM's own unwinding state
			// carries it, so this is not a second, new error.
			err = nil
		}
		if debugCalls {
			// fmt.Printf("[DEBUG call.go] Native function %s returned, err=%v, frameCount=%d, unwinding=%v\n",
			// 	nativeFunc.Name, err != nil, vm.frameCount, vm.unwinding)
		}

		// Check if an exception was thrown and a handler was found during the native call.
		// When handleCatchBlock is called: unwinding=false, handlerFound=true (if helperCallDepth > 0).
		// In this case, don't return the error - let the VM jump to the catch handler.
		if vm.handlerFound {
			return false, nil
		}

		if err != nil {
			// Return the error to the caller; VM will handle conversion at the call site
			return false, err
		}

		// Check if VM started unwinding during the native function call (e.g., due to
		// ToPrimitive calling valueOf/toString which threw an exception) but no handler was found yet.
		// In this case, don't store the result - let the exception propagate.
		if vm.unwinding {
			return false, nil
		}

		//fmt.Printf("DEBUG prepareCall: result=%v\n", result.Inspect())

		// Store result
		if int(destReg) < len(callerRegisters) {
			callerRegisters[destReg] = result
		} else {
			currentFrame.ip = callerIP
			return false, fmt.Errorf("Internal Error: Invalid destination register %d", destReg)
		}

		// Native function completed, no frame switch needed
		return false, nil

	case TypeNativeFunctionWithProps:
		// Handle native function with properties
		nativeFuncWithProps := calleeVal.AsNativeFunctionWithProps()

		// Arity checking (permissive)

		// Set the current 'this' value for native function access and restore after call
		oldThis := vm.currentThis
		vm.currentThis = thisValue
		// Execute immediately
		result, err := nativeFuncWithProps.Fn(args)
		vm.currentThis = oldThis
		if err == ErrUnwinding {
			// The native saw an exception already in flight (a user valueOf
			// threw inside a helper call): the VM's own unwinding state
			// carries it, so this is not a second, new error.
			err = nil
		}

		// Check if an exception was thrown and a handler was found during the native call.
		// When handleCatchBlock is called: unwinding=false, handlerFound=true (if helperCallDepth > 0).
		// In this case, don't return the error - let the VM jump to the catch handler.
		if vm.handlerFound {
			return false, nil
		}

		if err != nil {
			// Return error to be handled by the VM
			return false, err
		}

		// Check if VM started unwinding during the native function call but no handler was found yet.
		// In this case, don't store the result - let the exception propagate.
		if vm.unwinding {
			return false, nil
		}

		// Store result
		if int(destReg) < len(callerRegisters) {
			callerRegisters[destReg] = result
		} else {
			currentFrame.ip = callerIP
			return false, fmt.Errorf("Internal Error: Invalid destination register %d", destReg)
		}

		return false, nil

	case TypeAsyncNativeFunction:
		// Handle async native function that can call bytecode
		asyncNativeFunc := calleeVal.AsAsyncNativeFunction()

		// Arity checking
		if asyncNativeFunc.Arity >= 0 {
			if asyncNativeFunc.Variadic {
				if argCount < asyncNativeFunc.Arity {
					currentFrame.ip = callerIP
					return false, fmt.Errorf("Async native function expected at least %d arguments but got %d", asyncNativeFunc.Arity, argCount)
				}
			} else {
				// For non-variadic functions, allow fewer arguments if they might have optional parameters
				// This is a pragmatic fix for cases where the compiler doesn't properly pad optional parameters
				// Allow extra arguments (JavaScript behavior) - they are ignored by the native function
				// Allow fewer arguments - the native function implementation should handle undefined parameters
			}
		}

		// Execute async native function
		_, err := vm.executeAsyncNativeFunction(asyncNativeFunc, args, destReg, callerRegisters)
		if err != nil {
			currentFrame.ip = callerIP
			return false, err
		}

		// Result already stored by executeAsyncNativeFunction
		return false, nil

	case TypeBoundFunction:
		// Handle bound function - delegate to original function with bound 'this' and combined args
		boundFunc := calleeVal.AsBoundFunction()

		// Combine partial args with call-time args
		finalArgs := make([]Value, len(boundFunc.PartialArgs)+len(args))
		copy(finalArgs, boundFunc.PartialArgs)
		copy(finalArgs[len(boundFunc.PartialArgs):], args)

		// Call the original function with the bound 'this' value (ignore the provided thisValue)
		return vm.prepareCall(boundFunc.OriginalFunction, boundFunc.BoundThis, finalArgs, destReg, callerRegisters, callerIP)

	default:
		currentFrame.ip = callerIP
		// Throw a TypeError exception for non-callable values
		// Name the callee as written when the compiler recorded it (#622):
		// "o.run is not a function" beats "undefined is not a function".
		callee := calleeVal.TypeName()
		if currentFrame.closure != nil && currentFrame.closure.Fn != nil && currentFrame.closure.Fn.Chunk != nil {
			if name, ok := currentFrame.closure.Fn.Chunk.CallSiteNames[callerIP]; ok {
				callee = name
			}
		}
		errorMsg := fmt.Sprintf("%s is not a function", callee)

		// DEBUG: Add extra context to help identify what's undefined
		if calleeVal.Type() == TypeUndefined {
			// Try to provide more context by checking recent bytecode
			if debugCalls || true { // Temporarily always log undefined function calls
				// fmt.Fprintf(os.Stderr, "[DEBUG call.go] Attempting to call undefined value\n")
				// fmt.Fprintf(os.Stderr, "[DEBUG call.go] Frame count: %d\n", vm.frameCount)
				// fmt.Fprintf(os.Stderr, "[DEBUG call.go] Last 10 frames:\n") to see the recursion pattern

				// start := vm.frameCount - 10
				// if start < 0 {
				// 	start = 0
				// }
				// for i := start; i < vm.frameCount; i++ {
				// 	if vm.frames[i].closure != nil {
				// 		fmt.Fprintf(os.Stderr, "  [%d] %s\n", i, vm.frames[i].closure.Fn.Name)
				// 	} else {
				// 		fmt.Fprintf(os.Stderr, "  [%d] <unknown>\n", i)
				// 	}
				// }
				// fmt.Fprintf(os.Stderr, "[DEBUG call.go] Stack trace:\n%s\n", vm.CaptureStackTrace())
			}
		}

		vm.ThrowTypeError(errorMsg)
		// Return false to indicate we're not switching frames (exception was thrown)
		return false, nil
	}
}

// prepareMethodCall is a convenience wrapper for method calls that handles 'this' binding
func (vm *VM) prepareMethodCall(calleeVal Value, thisValue Value, args []Value, destReg byte, callerRegisters []Value, callerIP int) (bool, error) {
	// Debug logging
	// fmt.Printf("DEBUG prepareMethodCall: callee=%v, calleeType=%v, this=%v, args=%v\n",
	// 	calleeVal.Inspect(), calleeVal.Type(), thisValue.Inspect(), len(args))

	// For all function types, pass thisValue for frame setup and let prepareCall handle the 'this' setting
	return vm.prepareCall(calleeVal, thisValue, args, destReg, callerRegisters, callerIP)
}

// prepareDirectCall is like prepareCall but sets the isDirectCall flag so the frame returns immediately
func (vm *VM) prepareDirectCall(calleeVal Value, thisValue Value, args []Value, destReg byte, callerRegisters []Value, callerIP int) (bool, error) {
	// First call the regular prepareCall
	shouldSwitch, err := vm.prepareCall(calleeVal, thisValue, args, destReg, callerRegisters, callerIP)

	// If we created a new frame, mark it as a direct call
	if shouldSwitch && vm.frameCount > 0 {
		vm.frames[vm.frameCount-1].isDirectCall = true
	}

	return shouldSwitch, err
}

// ExceptionValueFromError extracts the JS value a Go error is carrying, for
// native code that needs to turn a Go error back into a JS value rather than
// re-throw it (rejecting a promise with it, aggregating it into a
// SuppressedError, ...).
//
// An ExceptionError already holds the real thrown value - a rich Error object
// with .code/.errno/.name/whatever the thrower built - and that value must
// survive. Only a Go error that never went through the exception machinery
// (an I/O failure, an internal invariant) has nothing better to offer than its
// message, and falls back to a plain string.
//
// Callers that want to *throw* rather than *inspect* should keep using the
// throwException(ee.GetExceptionValue()) idiom instead: that path also has to
// construct a real Error instance for the fallback case, which this helper
// deliberately does not do (it would change the rejection value of every
// existing caller at once).
func (vm *VM) ExceptionValueFromError(err error) Value {
	if ee, ok := err.(ExceptionError); ok {
		return ee.GetExceptionValue()
	}
	return NewString(err.Error())
}

// ordinaryCallBindThis is OrdinaryCallBindThis for a non-arrow function: a
// strict function gets thisValue as is; a sloppy one gets the global object
// for undefined/null and a wrapper object for a primitive.
func (vm *VM) ordinaryCallBindThis(fn *FunctionObject, thisValue Value) Value {
	if fn.Chunk.IsStrict {
		return thisValue
	}
	switch thisValue.Type() {
	case TypeUndefined, TypeNull:
		return NewValueFromPlainObject(vm.GlobalObject)
	case TypeFloatNumber, TypeIntegerNumber:
		return vm.NewNumberObject(thisValue.ToFloat())
	case TypeString:
		return vm.NewStringObject(thisValue.ToString())
	case TypeBoolean:
		return vm.NewBooleanObject(thisValue.AsBoolean())
	default:
		return thisValue
	}
}
