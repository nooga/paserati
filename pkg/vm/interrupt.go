package vm

import "sync"

// Stopping one run and carrying on (#803). Cancel ends the VM for good.
//
// A host that starts a nested run it may have to stop, say with a time limit,
// brackets it with PushInterrupt and pop. Between the two, everything the VM
// runs belongs to that run: the script, functions of other scripts it calls,
// callbacks of native functions, jobs the host drains. So being stopped is a
// state of the VM, not of single frames. Until pop:
//
//   - the run loop throws the interrupt's error before the next instruction;
//   - unwinding passes over catch, finally and iterator-closing handlers;
//   - natives that poll CheckCancelled get the error;
//   - a promise is not rejected with that error, so that no function waiting
//     for an interrupted one goes on later;
//   - no further jobs are started.
//
// The run loop has one flag to test for this and for Cancel.

type interruptScope struct {
	err     error // set once triggered
	value   Value // what is thrown for err, made on the VM's goroutine
	made    bool
	realm   *Realm
	pending asyncGenPending
}

type interrupts struct {
	mu     sync.Mutex
	scopes []*interruptScope // innermost last
}

// triggered returns the outermost scope that is to be stopped.
func (in *interrupts) triggered() *interruptScope {
	in.mu.Lock()
	defer in.mu.Unlock()
	for _, s := range in.scopes {
		if s.err != nil {
			return s
		}
	}
	return nil
}

// active reports whether the VM is running something that can be stopped.
func (in *interrupts) active() bool {
	in.mu.Lock()
	defer in.mu.Unlock()
	return len(in.scopes) > 0
}

// PushInterrupt makes what the VM runs from now on, until pop is called,
// something that can be stopped on its own.
//
// interrupt stops it: the innermost run ends as if err had been thrown, but
// JavaScript cannot catch it, its finally blocks do not run, and its async
// functions neither settle nor resume. It may be called from any goroutine, any
// number of times (the first counts), and does nothing after pop. If err is an
// ExceptionError the value in it is thrown, else an Error with its message.
//
// pop must be called on the VM's goroutine, when the run has returned and
// before any code outside it goes on. It returns the error the run was
// interrupted with, or nil. The run itself reports the same error the way it
// reports an exception, unless it was over before the interrupt was noticed.
//
//	interrupt, pop := vm.PushInterrupt()
//	timer := time.AfterFunc(limit, func() { interrupt(errTimeout) })
//	v, errs := p.RunScript(src, name)
//	timer.Stop()
//	if err := pop(); err != nil {
//		return vm.Undefined, err // an ordinary exception for the caller
//	}
//
// Scopes nest. Interrupting an outer one also stops the inner ones, with the
// outer one's error. Regular expression matching is not interruptible.
func (vm *VM) PushInterrupt() (interrupt func(err error), pop func() error) {
	in := &vm.interrupts
	s := &interruptScope{realm: vm.currentRealm, pending: asyncGenPending{vm.pendingAction, vm.pendingValue, vm.finallyDepth}}
	in.mu.Lock()
	in.scopes = append(in.scopes, s)
	depth := len(in.scopes)
	in.mu.Unlock()
	popped := false

	interrupt = func(err error) {
		in.mu.Lock()
		if popped || s.err != nil || err == nil {
			in.mu.Unlock()
			return
		}
		s.err = err
		vm.halt.Store(true)
		in.mu.Unlock()
		// Wake an event loop that is waiting for a timer or an external event.
		vm.GetAsyncRuntime().ScheduleMicrotask(func() {})
	}
	pop = func() error {
		in.mu.Lock()
		if popped {
			in.mu.Unlock()
			return s.err
		}
		popped = true
		in.scopes = in.scopes[:depth-1]
		halt := vm.cancelled.Load()
		for _, outer := range in.scopes {
			halt = halt || outer.err != nil
		}
		vm.halt.Store(halt)
		in.mu.Unlock()
		if s.err != nil {
			// The run may have been stopped inside a finally block.
			vm.pendingAction, vm.pendingValue, vm.finallyDepth = s.pending.action, s.pending.value, s.pending.finallyDepth
		}
		return s.err
	}
	return interrupt, pop
}

// interruptValue returns the value to throw if the VM is running something
// that is to be stopped. Only for the VM's goroutine.
//
//go:noinline
func (vm *VM) interruptValue() (Value, bool) {
	s := vm.interrupts.triggered()
	if s == nil {
		return Undefined, false
	}
	if !s.made {
		if ee, ok := s.err.(ExceptionError); ok {
			s.value = ee.GetExceptionValue()
		} else {
			// Not disturbing an exception already on its way.
			unwinding, crossed, exc, has := vm.unwinding, vm.unwindingCrossedNative, vm.currentException, vm.hasException
			_, _ = vm.inRealm(s.realm, func() (Value, error) {
				s.value = vm.ExceptionValueFromError(vm.newErrorHelper("Error", s.err.Error()))
				return s.value, nil
			})
			vm.unwinding, vm.unwindingCrossedNative, vm.currentException, vm.hasException = unwinding, crossed, exc, has
		}
		s.made = true
	}
	return s.value, true
}

// isInterruptError reports whether v is what a run now being stopped throws.
func (vm *VM) isInterruptError(v Value) bool {
	if !vm.halt.Load() {
		return false
	}
	s := vm.interrupts.triggered()
	return s != nil && s.made && s.value.Is(v)
}

// Interrupted reports whether the VM is running something that is to be
// stopped (not whether it is cancelled).
func (vm *VM) Interrupted() bool {
	return vm.halt.Load() && vm.interrupts.triggered() != nil
}

// throwInterrupt ends the current run at the instruction at ip.
//
//go:noinline
func (vm *VM) throwInterrupt(frame *CallFrame, ip int) {
	frame.ip = ip
	if v, ok := vm.interruptValue(); ok {
		vm.throwException(v)
	}
}
