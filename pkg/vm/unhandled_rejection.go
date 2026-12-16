package vm

import "sync"

// Unhandled promise rejection tracking (#120).
//
// A promise that is rejected while it has no reject reaction is recorded. A
// reaction attached later (a .then/.catch/await, even from a microtask of the
// same turn) marks it handled. When the microtask queue drains, the promises
// still unhandled are handed to the host's hook, matching the point at which
// Node raises 'unhandledRejection'.
//
// Tracking is off until a host installs a hook with
// SetUnhandledRejectionHandler: an embedder or test runner that doesn't ask
// for the report sees no behaviour change.

// UnhandledRejectionHandler is called once per promise that was rejected and
// still has no handler when the microtask queue drains.
type UnhandledRejectionHandler func(reason Value, promise Value)

// RejectionHandledHandler is called once for a promise that was passed to
// the UnhandledRejectionHandler and later got a reject reaction: Node's
// 'rejectionHandled' (V8's kPromiseHandlerAddedAfterReject).
type RejectionHandledHandler func(promise Value)

type rejectionTracker struct {
	mu      sync.Mutex
	hook    UnhandledRejectionHandler
	pending []*PromiseObject
	// handledHook and reported track the promises already reported as
	// unhandled, but only while a host listens for rejectionHandled.
	handledHook RejectionHandledHandler
	reported    []*PromiseObject
}

// SetRejectionHandledHandler installs (or, with nil, removes) the hook told
// when a handler is attached to a promise after it was reported as an
// unhandled rejection. It is called from ProcessUnhandledRejections, the
// first time the microtask queue drains after the handler was attached.
// Only promises reported while this hook is installed are watched.
func (vm *VM) SetRejectionHandledHandler(h RejectionHandledHandler) {
	vm.rejections.mu.Lock()
	defer vm.rejections.mu.Unlock()
	vm.rejections.handledHook = h
	if h == nil {
		vm.rejections.reported = nil
	}
}

// SetUnhandledRejectionHandler installs (or, with nil, removes) the hook that
// receives unhandled rejections.
func (vm *VM) SetUnhandledRejectionHandler(h UnhandledRejectionHandler) {
	vm.rejections.mu.Lock()
	defer vm.rejections.mu.Unlock()
	vm.rejections.hook = h
	if h == nil {
		vm.rejections.pending = nil
	}
}

// trackRejection records a promise that has just been rejected. Safe to call
// from any goroutine.
func (vm *VM) trackRejection(p *PromiseObject) {
	vm.rejections.mu.Lock()
	defer vm.rejections.mu.Unlock()
	if vm.rejections.hook == nil {
		return
	}
	p.mu.Lock()
	handled := p.handled
	p.mu.Unlock()
	if !handled {
		vm.rejections.pending = append(vm.rejections.pending, p)
	}
}

// ProcessUnhandledRejections reports every tracked promise that is still
// unhandled and reports whether it called the hook at all. The host event
// loop calls it each time the microtask queue drains.
//
// It also tells the RejectionHandledHandler, if one is installed, about each
// earlier-reported promise that has since been handled.
func (vm *VM) ProcessUnhandledRejections() bool {
	called := vm.processLateHandledRejections()

	vm.rejections.mu.Lock()
	hook := vm.rejections.hook
	pending := vm.rejections.pending
	vm.rejections.pending = nil
	vm.rejections.mu.Unlock()
	if hook == nil || len(pending) == 0 {
		return called
	}
	for _, p := range pending {
		p.mu.Lock()
		handled, reason := p.handled, p.Result
		p.mu.Unlock()
		if handled {
			continue
		}
		called = true
		vm.rejections.mu.Lock()
		if vm.rejections.handledHook != nil {
			vm.rejections.reported = append(vm.rejections.reported, p)
		}
		vm.rejections.mu.Unlock()
		hook(reason, Value{typ: TypePromise, obj: promiseToUnsafe(p)})
	}
	return called
}

// processLateHandledRejections calls the RejectionHandledHandler for each
// reported promise that has a reject reaction now, and stops watching it.
func (vm *VM) processLateHandledRejections() bool {
	vm.rejections.mu.Lock()
	hook := vm.rejections.handledHook
	if hook == nil || len(vm.rejections.reported) == 0 {
		vm.rejections.mu.Unlock()
		return false
	}
	var handled []*PromiseObject
	still := vm.rejections.reported[:0]
	for _, p := range vm.rejections.reported {
		p.mu.Lock()
		h := p.handled
		p.mu.Unlock()
		if h {
			handled = append(handled, p)
		} else {
			still = append(still, p)
		}
	}
	for i := len(still); i < len(vm.rejections.reported); i++ {
		vm.rejections.reported[i] = nil // don't pin a handled promise
	}
	vm.rejections.reported = still
	vm.rejections.mu.Unlock()
	for _, p := range handled {
		hook(Value{typ: TypePromise, obj: promiseToUnsafe(p)})
	}
	return len(handled) > 0
}

// FormatUnhandledRejection formats a rejection reason the way an uncaught
// exception is displayed, with the established "Uncaught (in promise)" prefix.
func (vm *VM) FormatUnhandledRejection(reason Value) string {
	msg := "Uncaught (in promise): " + vm.formatExceptionDisplay(reason)
	if reason.Type() == TypeObject {
		if stack := vm.errorStackFramesForDisplay(reason.AsPlainObject()); stack != "" {
			msg += "\n" + stack
		}
	}
	return msg
}
