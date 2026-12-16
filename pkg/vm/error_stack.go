package vm

// V8 gives every error (and every Error.captureStackTrace target) an own,
// non-enumerable, configurable "stack" accessor. The frames are captured when
// the error is created, but the string - the "Name: message" header, or
// whatever Error.prepareStackTrace returns - is built on the first read, so it
// sees a name or message that a subclass constructor assigned after super().
// The first successful read is cached; a read that throws (a throwing name
// getter or prepareStackTrace) caches nothing. Assigning to stack replaces the
// value and keeps the accessor.
//
// The frames live in the hidden [[ErrorStack]] state below. The shared
// getter/setter pair is created by pkg/builtins (ErrorStackGetter/Setter);
// until it exists, InstallErrorStack falls back to an eager data property.

// ErrorStackState is an object's [[ErrorStack]] internal slot.
type ErrorStackState struct {
	frames    []StackFrame
	value     Value
	formatted bool
}

// Frames returns the frames captured when the stack was installed.
func (s *ErrorStackState) Frames() []StackFrame { return s.frames }

// Value returns the cached stack value, if the stack has been read or set.
func (s *ErrorStackState) Value() (Value, bool) { return s.value, s.formatted }

// SetValue caches v as the stack value (first read, or an assignment).
func (s *ErrorStackState) SetValue(v Value) {
	s.value, s.formatted = v, true
	s.frames = nil
}

// ErrorStackHolder finds the object whose [[ErrorStack]] backs a read of
// receiver.stack: receiver itself or the nearest ordinary object on its
// prototype chain that has one (`Object.create(err).stack` reads err's).
func (vm *VM) ErrorStackHolder(receiver Value) (Value, *ErrorStackState) {
	for depth := 0; depth < 10000 && receiver.Type() == TypeObject; depth++ {
		po := receiver.AsPlainObject()
		if po.errorStack != nil {
			return receiver, po.errorStack
		}
		receiver = po.GetPrototype()
	}
	return Undefined, nil
}

// InstallErrorStack captures the current stack (honoring
// Error.stackTraceLimit; exclude, if non-nil, drops its own frame and
// everything above it, as Error.captureStackTrace's constructorOpt does) and
// gives target a lazily formatted "stack" accessor.
func (vm *VM) InstallErrorStack(target Value, exclude *FunctionObject) error {
	frames := vm.getStackFramesExcludingLimited(exclude, vm.stackTraceLimit())
	if target.Type() == TypeObject && vm.ErrorStackGetter.IsCallable() {
		po := target.AsPlainObject()
		enumerable, configurable := false, true
		if !po.DefineAccessorProperty("stack", vm.ErrorStackGetter, true, vm.ErrorStackSetter, true, &enumerable, &configurable) {
			return vm.NewTypeError("Cannot redefine property: stack")
		}
		po.errorStack = &ErrorStackState{frames: frames}
		return nil
	}
	// Eager fallback: a target that is not an ordinary object, or a stack
	// captured before the builtins installed the accessor pair.
	var stack Value
	if prepare, ok := vm.errorCtorProp("prepareStackTrace"); ok && prepare.IsCallable() {
		v, err := vm.Call(prepare, Undefined, []Value{target, vm.buildCallSites(frames)})
		if err != nil {
			return err
		}
		stack = v
	} else {
		stack = NewString(vm.stackWithHeader(target, vm.formatStackFrames(frames)))
	}
	if target.Type() == TypeObject {
		target.AsPlainObject().SetOwnNonEnumerable("stack", stack)
		return nil
	}
	return vm.SetProperty(target, "stack", stack)
}

// installErrorStackQuiet is InstallErrorStack for errors the VM builds
// itself, where a failure to attach a stack must not replace the error.
func (vm *VM) installErrorStackQuiet(errObj *PlainObject) {
	_ = vm.InstallErrorStack(NewValueFromPlainObject(errObj), nil)
}

// BuildCallSites is buildCallSites for the stack getter in pkg/builtins.
func (vm *VM) BuildCallSites(frames []StackFrame) Value { return vm.buildCallSites(frames) }

// FormatStackFrames formats frames as the "    at ..." lines of a stack.
func (vm *VM) FormatStackFrames(frames []StackFrame) string { return vm.formatStackFrames(frames) }

// ErrorCtorProp reads a property of the Error constructor
// (prepareStackTrace, stackTraceLimit) without running user code.
func (vm *VM) ErrorCtorProp(name string) (Value, bool) { return vm.errorCtorProp(name) }

// errorStackFramesForDisplay returns the "    at ..." lines of obj's stack
// for the uncaught-error printers, which show the header themselves. It never
// runs user code: an unread lazy stack is formatted from its frames.
func (vm *VM) errorStackFramesForDisplay(obj *PlainObject) string {
	if st := obj.errorStack; st != nil {
		if v, ok := st.Value(); ok {
			if v.Type() == TypeString {
				return StackFramesOnly(v.ToString())
			}
			return ""
		}
		return vm.formatStackFrames(st.frames)
	}
	if v, ok := obj.GetOwn("stack"); ok {
		return StackFramesOnly(v.ToString())
	}
	return ""
}
