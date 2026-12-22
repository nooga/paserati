package vm

// callSuspendable calls a generator, async or async generator function: it
// puts the generator object or promise in callerRegisters[destReg], or throws
// what initializing the parameters threw. prepareCall keeps it out of line so
// that ordinary calls test for all three at once.
//
//go:noinline
func (vm *VM) callSuspendable(calleeVal, thisValue Value, args []Value, destReg byte, callerRegisters []Value) {
	closure := calleeVal.AsClosure()
	fn := closure.Fn
	boundThis := vm.ordinaryCallBindThis(fn, thisValue)

	if !fn.IsGenerator {
		// An async arrow function still has a lexical 'this' binding - it
		// must use its captured 'this', not the call site's receiver
		// (see paserati#199).
		if fn.IsArrowFunction {
			boundThis = closure.CapturedThis
		}
		callerRegisters[destReg] = vm.executeAsyncFunction(calleeVal, boundThis, args)
		return
	}

	// Create a generator object instead of calling the function
	var genVal Value
	var genObj *GeneratorObject
	fallbackPrototype := &vm.GeneratorPrototype
	if fn.IsAsync {
		genVal = NewAsyncGenerator(calleeVal)
		genObj = (*GeneratorObject)(genVal.AsAsyncGenerator())
		fallbackPrototype = &vm.AsyncGeneratorPrototype
	} else {
		genVal = NewGenerator(calleeVal)
		genObj = genVal.AsGenerator()
	}

	// Store the arguments and 'this' value for when the generator starts
	genObj.Args = append(make([]Value, 0, len(args)), args...)
	genObj.This = boundThis

	// Execute generator prologue synchronously (parameter initialization)
	// Only execute if prologue hasn't been run yet (state is GeneratorStart)
	if genObj.State == GeneratorStart {
		callerFrame := &vm.frames[vm.frameCount-1]
		callerIP := callerFrame.ip
		if vm.executeGeneratorPrologue(genObj) != InterpretOK {
			// Prologue failed - throw the saved exception fresh (frame.ip already set to handler by throwException)
			vm.throwException(vm.lastThrownException)
			return
		}
		// Prologue succeeded - restore caller IP
		callerFrame.ip = callerIP
	}

	// Set the generator's prototype AFTER prologue execution (per ECMAScript spec 14.4.10).
	// The spec says the generator object is created after FunctionDeclarationInstantiation,
	// which means default parameter expressions can modify .prototype before it's read.
	// GetPrototypeWithVM creates the prototype lazily if nothing has read it yet.
	// If .prototype is not an object, the intrinsic one is used.
	genObj.Prototype = *fallbackPrototype
	if prototypeVal := closure.GetPrototypeWithVM(vm); prototypeVal.IsObject() && prototypeVal.Type() == TypeObject {
		genObj.Prototype = prototypeVal
	}
	callerRegisters[destReg] = genVal
}
