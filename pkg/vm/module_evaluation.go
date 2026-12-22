package vm

import (
	"fmt"
	"slices"

	"github.com/nooga/paserati/pkg/errors"
)

// Module evaluation (ECMA-262 16.2.1.6.1.3, Evaluate and the abstract
// operations below it).
//
// Evaluating a module first evaluates the modules it requests, depth first
// and in source order. A module whose top level awaits runs as an async
// function: its body suspends at the await and resumes from the job queue.
// Its siblings do not wait for it, but every module that depends on it, at
// any depth, does. A cycle of modules counts as one unit, represented by its
// root (the member evaluated last), so whoever waits for a member waits for
// the root.
//
// The host's entry module differs in one way: its code is run by Interpret,
// not from here. Its first OpEvalModule evaluates everything it requests
// (evaluateEntryRequests) and, when some of that is asynchronous, runs the
// event loop until it is done.

type moduleState uint8

const (
	moduleLinked moduleState = iota
	moduleEvaluating
	moduleEvaluatingAsync
	moduleEvaluated
)

// moduleEvaluation is the part of a Cyclic Module Record evaluation uses.
type moduleEvaluation struct {
	state   moduleState
	failure *moduleFailure // [[EvaluationError]]

	walk            *moduleWalk // the walk that found the module, while evaluating
	index, ancestor int         // [[DFSIndex]], [[DFSAncestorIndex]]
	cycleRoot       *ModuleContext

	// order is [[AsyncEvaluationOrder]]: zero for a module that evaluates
	// synchronously or is done.
	order   uint64
	pending int              // [[PendingAsyncDependencies]]
	parents []*ModuleContext // [[AsyncParentModules]]

	// waiters are told, each in a job of its own, when evaluation is over
	// (the reactions of [[TopLevelCapability]]).
	waiters []func(*moduleFailure)

	entry   bool // the host runs the module's code
	entered bool // the module's requests have been evaluated, or are being

	requestsDone bool // entry only: its code goes on to set up its bindings
}

// moduleFailure is how evaluating or loading a module failed.
type moduleFailure struct {
	thrown    Value // meaningful only with hasThrown: a module may throw undefined
	hasThrown bool
	errs      []errors.PaseratiError
}

// thrownModuleFailure is the failure of a module that threw exc.
func (vm *VM) thrownModuleFailure(exc Value) *moduleFailure {
	return moduleFailureFrom([]errors.PaseratiError{vm.UncaughtError(exc)})
}

// moduleFailureFrom is the failure reported as errs.
func moduleFailureFrom(errs []errors.PaseratiError) *moduleFailure {
	f := &moduleFailure{errs: errs}
	if len(errs) > 0 {
		if re, ok := errs[0].(*errors.RuntimeError); ok {
			f.thrown, f.hasThrown = re.Thrown.(Value)
		}
	}
	return f
}

// internalModuleFailure is a failure that is not a JavaScript exception.
func (vm *VM) internalModuleFailure(format string, args ...any) *moduleFailure {
	vm.runtimeError(format, args...)
	return vm.takeModuleFailure()
}

// takeModuleFailure turns the last recorded error into a failure.
func (vm *VM) takeModuleFailure() *moduleFailure {
	n := len(vm.errors)
	if n == 0 {
		return &moduleFailure{}
	}
	err := vm.errors[n-1]
	vm.errors = vm.errors[:n-1]
	return moduleFailureFrom([]errors.PaseratiError{err})
}

// moduleFailureReason is the value a promise for the module is rejected with.
func (vm *VM) moduleFailureReason(f *moduleFailure, specifier string) Value {
	if f.hasThrown {
		return f.thrown
	}
	msg := fmt.Sprintf("Failed to load module '%s'", specifier)
	if n := len(f.errs); n > 0 {
		msg = f.errs[n-1].Error()
		if re, ok := f.errs[n-1].(*errors.RuntimeError); ok && re.Resolution {
			if ee, ok := vm.NewSyntaxError(msg).(ExceptionError); ok {
				return ee.GetExceptionValue()
			}
		}
	}
	errObj := NewObject(vm.ErrorPrototype).AsPlainObject()
	errObj.SetOwnNonEnumerable("name", NewString("Error"))
	errObj.SetOwnNonEnumerable("message", NewString(msg))
	return NewValueFromPlainObject(errObj)
}

// moduleWalk is one depth-first walk over a module graph (the stack and index
// of InnerModuleEvaluation).
type moduleWalk struct {
	vm    *VM
	stack []*ModuleContext
	next  int
}

func (w *moduleWalk) enter(ctx *ModuleContext) {
	e := &ctx.evaluation
	e.state, e.entered = moduleEvaluating, true
	e.walk, e.index, e.ancestor, e.order = w, w.next, w.next, 0
	w.next++
	ctx.executing = true
	w.stack = append(w.stack, ctx)
}

// evaluate is InnerModuleEvaluation.
func (w *moduleWalk) evaluate(ctx *ModuleContext) *moduleFailure {
	vm, e := w.vm, &ctx.evaluation
	if e.state != moduleLinked {
		return e.failure
	}
	w.enter(ctx)
	if f := w.evaluateRequests(ctx); f != nil {
		return f
	}
	if e.pending > 0 || ctx.chunk.HasAwait {
		vm.markAsync(ctx)
		if e.pending == 0 {
			vm.startAsyncModule(ctx)
		}
	} else {
		if f := vm.runModuleBody(ctx); f != nil {
			return f
		}
		vm.moduleBodyDone(ctx)
	}
	w.leave(ctx)
	return nil
}

// evaluateRequests evaluates the modules ctx requests and counts the ones it
// has to wait for.
func (w *moduleWalk) evaluateRequests(ctx *ModuleContext) *moduleFailure {
	vm, e := w.vm, &ctx.evaluation
	for _, path := range ctx.chunk.ModuleRequests {
		dep, f := vm.requestedModule(path, ctx)
		if f == nil {
			f = w.evaluate(dep)
		}
		if f != nil {
			return f
		}
		if d := &dep.evaluation; d.state == moduleEvaluating {
			// A module of another walk is one whose code called into the
			// host, which came back here: it counts as evaluated.
			if d.walk == w {
				e.ancestor = min(e.ancestor, d.ancestor)
			}
		} else if d.cycleRoot != nil {
			dep = d.cycleRoot
			if dep.evaluation.failure != nil {
				return dep.evaluation.failure
			}
		}
		if dep != ctx && dep.evaluation.order != 0 {
			e.pending++
			dep.evaluation.parents = append(dep.evaluation.parents, ctx)
		}
	}
	return nil
}

// leave closes the cycle ctx is the root of, if it is one.
func (w *moduleWalk) leave(ctx *ModuleContext) {
	if ctx.evaluation.ancestor != ctx.evaluation.index {
		return
	}
	for {
		m := w.stack[len(w.stack)-1]
		w.stack = w.stack[:len(w.stack)-1]
		e := &m.evaluation
		e.cycleRoot, e.walk = ctx, nil
		switch {
		case e.order != 0:
			e.state = moduleEvaluatingAsync
		case !e.entry: // an entry module is evaluated when the host says so
			e.state = moduleEvaluated
			w.vm.settleModule(m)
		}
		if m == ctx {
			return
		}
	}
}

// fail marks every module still on the stack as failed.
func (w *moduleWalk) fail(f *moduleFailure) {
	for _, m := range w.stack {
		w.vm.moduleFailed(m, f)
	}
	w.stack = nil
}

// requestedModule returns the module path names in from.
func (vm *VM) requestedModule(path string, from *ModuleContext) (*ModuleContext, *moduleFailure) {
	saved := vm.currentModulePath
	if from.resolvedPath != "" {
		vm.currentModulePath = from.resolvedPath
	}
	defer func() { vm.currentModulePath = saved }()
	ctx, status := vm.moduleContextFor(path)
	if status != InterpretOK {
		return nil, vm.takeModuleFailure()
	}
	return ctx, nil
}

// evaluateModule starts evaluating ctx unless that has been done. It may
// still be evaluating asynchronously afterwards.
func (vm *VM) evaluateModule(ctx *ModuleContext) {
	if ctx.evaluation.state != moduleLinked {
		return
	}
	w := &moduleWalk{vm: vm}
	if f := w.evaluate(ctx); f != nil {
		w.fail(f)
	}
}

// evaluationRoot is the module whose evaluation ctx's importers wait for.
func (ctx *ModuleContext) evaluationRoot() *ModuleContext {
	if root := ctx.evaluation.cycleRoot; root != nil {
		return root
	}
	return ctx
}

// whenEvaluated evaluates ctx if that has not been done and calls fn once it
// is over (Evaluate, and PerformPromiseThen on its promise): in a job if the
// module had to wait for something, otherwise before it returns. The spec has a
// job in both cases; see EvaluateImportsInJobs.
func (vm *VM) whenEvaluated(ctx *ModuleContext, fn func(*moduleFailure)) {
	vm.evaluateModule(ctx)
	root := ctx.evaluationRoot()
	if root.evaluation.state == moduleEvaluated {
		fn(root.evaluation.failure)
		return
	}
	root.evaluation.waiters = append(root.evaluation.waiters, fn)
}

func (vm *VM) settleModule(ctx *ModuleContext) {
	waiters, f := ctx.evaluation.waiters, ctx.evaluation.failure
	ctx.evaluation.waiters = nil
	for _, fn := range waiters {
		vm.scheduleInRealm(func() { fn(f) })
	}
}

// scheduleInRealm queues a job that runs in the realm current now.
func (vm *VM) scheduleInRealm(job func()) {
	vm.EnqueueJob(vm.currentRealm, vm.bindRealm(job))
}

func (vm *VM) bindRealm(job func()) func() {
	realm := vm.currentRealm
	return func() {
		if realm == nil || realm == vm.currentRealm {
			job()
			return
		}
		vm.WithRealm(realm, job)
	}
}

func (vm *VM) markAsync(ctx *ModuleContext) {
	vm.asyncEvaluations++
	ctx.evaluation.order = vm.asyncEvaluations
}

// moduleBodyDone records that ctx's code ran to completion.
func (vm *VM) moduleBodyDone(ctx *ModuleContext) {
	ctx.executing, ctx.executed = false, true
	vm.collectModuleExports(ctx.resolvedPath, ctx)
}

func (vm *VM) moduleFailed(ctx *ModuleContext, f *moduleFailure) {
	e := &ctx.evaluation
	e.state, e.failure, e.order, e.walk = moduleEvaluated, f, 0, nil
	ctx.executing = false
	vm.settleModule(ctx)
}

// startAsyncModule is ExecuteAsyncModule: it runs ctx's code as an async
// function, up to its first await.
func (vm *VM) startAsyncModule(ctx *ModuleContext) {
	fn := &FunctionObject{
		Chunk:               ctx.chunk,
		Name:                "module:" + ctx.resolvedPath,
		RegisterSize:        min(max(ctx.chunk.MaxRegs, 128), RegFileSize), // as in runModuleBody
		NameBindingRegister: -1,
		IsAsync:             true,
		HomeRealm:           vm.currentRealm,
	}
	saved := vm.currentModulePath
	vm.currentModulePath = ctx.resolvedPath
	body := vm.executeAsyncFunction(NewClosure(fn, nil), Undefined, nil).AsPromise()
	vm.currentModulePath = saved

	var reason Value
	fulfilled := vm.bindRealm(func() {
		if ctx.evaluation.state != moduleEvaluated { // failed meanwhile
			vm.moduleBodyDone(ctx)
			vm.asyncModuleFulfilled(ctx)
		}
	})
	rejected := vm.bindRealm(func() { vm.asyncModuleRejected(ctx, vm.thrownModuleFailure(reason)) })
	state := body.addAwaitReactions(
		PromiseReaction{Handler: Undefined, Resolve: func(Value) { fulfilled() }, Reject: func(Value) {}, realm: vm.currentRealm},
		PromiseReaction{Handler: Undefined, Resolve: func(Value) {}, Reject: func(v Value) { reason = v; rejected() }, realm: vm.currentRealm},
	)
	if state != PromisePending {
		vm.triggerPromiseReactions(body, state == PromiseFulfilled)
	}
}

// asyncModuleFulfilled is AsyncModuleExecutionFulfilled: ctx is done, which
// may have been the last thing some of its importers waited for.
func (vm *VM) asyncModuleFulfilled(ctx *ModuleContext) {
	vm.asyncModuleDone(ctx)

	var ready []*ModuleContext
	ctx.gatherAvailableAncestors(&ready)
	slices.SortFunc(ready, func(a, b *ModuleContext) int {
		if a.evaluation.order < b.evaluation.order {
			return -1
		}
		return 1
	})
	for _, m := range ready {
		switch {
		case m.evaluation.state == moduleEvaluated: // failed meanwhile
		case m.evaluation.entry: // evaluateEntryRequests is watching
		case m.chunk.HasAwait:
			vm.startAsyncModule(m)
		default:
			if f := vm.runModuleBody(m); f != nil {
				vm.asyncModuleRejected(m, f)
				continue
			}
			vm.moduleBodyDone(m)
			vm.asyncModuleDone(m)
		}
	}
}

func (vm *VM) asyncModuleDone(ctx *ModuleContext) {
	ctx.evaluation.state, ctx.evaluation.order = moduleEvaluated, 0
	vm.settleModule(ctx)
}

// gatherAvailableAncestors collects the importers of ctx that have nothing
// left to wait for.
func (ctx *ModuleContext) gatherAvailableAncestors(ready *[]*ModuleContext) {
	for _, m := range ctx.evaluation.parents {
		if m.evaluationRoot().evaluation.failure != nil || slices.Contains(*ready, m) {
			continue
		}
		m.evaluation.pending--
		if m.evaluation.pending == 0 {
			*ready = append(*ready, m)
			if !m.chunk.HasAwait && !m.evaluation.entry {
				m.gatherAvailableAncestors(ready)
			}
		}
	}
}

// asyncModuleRejected is AsyncModuleExecutionRejected: ctx failed, and with
// it everything that waits for it.
func (vm *VM) asyncModuleRejected(ctx *ModuleContext, f *moduleFailure) {
	if ctx.evaluation.state == moduleEvaluated {
		return
	}
	vm.moduleFailed(ctx, f)
	for _, m := range ctx.evaluation.parents {
		vm.asyncModuleRejected(m, f)
	}
}

// executeModule evaluates the module modulePath names at the current import
// site and waits for it, running the event loop if it is asynchronous. A
// module that is being evaluated already is left alone.
func (vm *VM) executeModule(modulePath string) *moduleFailure {
	ctx, status := vm.moduleContextFor(modulePath)
	if status != InterpretOK {
		return vm.takeModuleFailure()
	}
	if ctx.evaluation.state == moduleLinked {
		vm.evaluateModule(ctx)
		root := ctx.evaluationRoot()
		if !vm.runEventLoopUntil(func() bool { return root.evaluation.state != moduleEvaluatingAsync }) {
			return vm.stuckModuleFailure()
		}
	}
	if ctx.executed && len(ctx.exports) == 0 {
		vm.collectModuleExports(modulePath, ctx)
	}
	return ctx.evaluation.failure
}

// stuckModuleFailure is why runEventLoopUntil gave up.
func (vm *VM) stuckModuleFailure() *moduleFailure {
	if v, ok := vm.interruptValue(); ok {
		return vm.thrownModuleFailure(v)
	}
	return vm.internalModuleFailure(topLevelAwaitStuck)
}

const topLevelAwaitStuck = "Top-level await: promise remains pending with no microtasks to process"

// evalRequestedModule is OpEvalModule: code of chunk needs the module at path
// evaluated. Only an entry module's code gets here before that has happened.
//
//go:noinline
func (vm *VM) evalRequestedModule(path string, chunk *Chunk) *moduleFailure {
	own := vm.moduleContexts[chunk.ModulePath]
	if own != nil && own.chunk == chunk && own.evaluation.entered {
		return own.evaluation.failure
	}
	if len(chunk.ModuleRequests) == 0 {
		return vm.executeModule(path)
	}
	if own == nil || own.chunk != chunk {
		if ctx := vm.moduleContexts[path]; ctx != nil && ctx.evaluation.state == moduleEvaluated && ctx.evaluation.failure == nil {
			return nil
		}
		// Not registered with RegisterExecutingModule: nothing can refer
		// back to it, but its requests are evaluated the same way.
		own = &ModuleContext{chunk: chunk, resolvedPath: chunk.ModulePath, evaluation: moduleEvaluation{entry: true}}
	}
	return vm.evaluateEntryRequests(own)
}

// evaluateEntryRequests evaluates everything the entry module ctx requests,
// so that its own code can run.
func (vm *VM) evaluateEntryRequests(ctx *ModuleContext) *moduleFailure {
	e := &ctx.evaluation
	w := &moduleWalk{vm: vm}
	w.enter(ctx)
	if f := w.evaluateRequests(ctx); f != nil {
		w.fail(f)
		return f
	}
	if e.pending > 0 || ctx.chunk.HasAwait {
		vm.markAsync(ctx)
	}
	w.leave(ctx)
	if !vm.runEventLoopUntil(func() bool { return e.pending == 0 || e.failure != nil }) {
		return vm.stuckModuleFailure()
	}
	e.requestsDone = true
	return e.failure
}

// HasModule reports whether the current realm has an instance of the module
// at resolvedPath.
func (vm *VM) HasModule(resolvedPath string) bool {
	return vm.moduleContexts[resolvedPath] != nil
}

// SettleExecutingModule reports that the code of a module registered with
// RegisterExecutingModule has run, with the errors that ended it, if any:
// modules and import() calls that wait for it can go on.
func (vm *VM) SettleExecutingModule(resolvedPath string, errs []errors.PaseratiError) {
	ctx := vm.moduleContexts[resolvedPath]
	if ctx == nil || !ctx.evaluation.entry || ctx.evaluation.state == moduleEvaluated {
		return
	}
	if len(errs) == 0 {
		vm.asyncModuleFulfilled(ctx)
		return
	}
	vm.asyncModuleRejected(ctx, moduleFailureFrom(errs))
}

// runEventLoopUntil runs jobs, timers and host events until done reports
// true. It reports false if there is nothing left to run before that.
//
//go:noinline
func (vm *VM) runEventLoopUntil(done func() bool) bool {
	rt := vm.GetAsyncRuntime()
	var own MicrotaskQueue
	if vm.currentRealm != nil {
		own = vm.currentRealm.Microtasks
	}
	for retries := 0; !done(); {
		if vm.Interrupted() {
			return false
		}
		switch {
		case own != nil && own.RunUntilIdle():
		case rt.RunNextTicks(), rt.RunUntilIdle(), rt.RunDueTimers(), rt.RunMacrotasks():
		case rt.HasPendingExternalOps():
			rt.WaitForExternalOp()
		case rt.HasPendingTimers():
			rt.WaitForIdleProgress()
		// Each check above locks the runtime's mutex separately, so a
		// background goroutine can schedule a job and end its external
		// operation between two of them, and all of them miss it (#238).
		// HasPendingWork is one snapshot: if it says something is pending,
		// try again. Capped, in case something really is stuck.
		case rt.HasPendingWork() && retries < 1_000_000:
			retries++
		default:
			return false
		}
	}
	return true
}
