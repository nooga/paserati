package vm

// Which queue a promise job goes to (HostEnqueuePromiseJob, ECMA-262 9.5.5).
//
// Normally all realms share the async runtime's microtask queue. A realm whose
// Microtasks field is set has its own: the jobs of its functions wait there
// until the host runs them with DrainMicrotasksOf, and the event loop leaves
// them alone. That is what node:vm's microtaskMode "afterEvaluate" is (#804).

// MicrotaskQueue holds jobs in order. runtime.NewMicrotaskQueue makes one, and
// a host can wrap it, or share one among realms.
type MicrotaskQueue interface {
	ScheduleMicrotask(job func())
	// RunUntilIdle runs the jobs queued at this moment, or more, and reports
	// whether there were any.
	RunUntilIdle() bool
}

// EnqueueJob queues job as one of realm's: in its own queue if it has one,
// else (or if realm is nil) in the shared one.
func (vm *VM) EnqueueJob(realm *Realm, job func()) {
	if realm != nil && realm.Microtasks != nil {
		realm.Microtasks.ScheduleMicrotask(func() {
			if !vm.Interrupted() { // else dropped, see DrainMicrotasksOf
				job()
			}
		})
		return
	}
	vm.GetAsyncRuntime().ScheduleMicrotask(func() {
		if vm.Interrupted() {
			// Other code's job, drained within a run that is being stopped.
			vm.EnqueueJob(nil, job)
			return
		}
		job()
	})
}

// DrainMicrotasksOf runs the jobs of realm's functions, those they queue in
// turn included, until none is left. For a realm without a queue of its own
// that is DrainMicrotasks. If the run is interrupted (PushInterrupt), the jobs
// left in the realm's own queue are dropped.
func (vm *VM) DrainMicrotasksOf(realm *Realm) {
	q := realm.Microtasks
	if q == nil {
		vm.DrainMicrotasks()
		return
	}
	drain := func() {
		for !vm.cancelled.Load() && q.RunUntilIdle() {
		}
	}
	if realm == vm.currentRealm {
		drain()
		return
	}
	vm.WithRealm(realm, drain)
}

// jobRealm is the realm the job of a reaction with these handlers belongs to:
// that of the first that is a function, else the current one. A native function
// is of the realm in its HomeRealm, or of the current one if that is not set.
func (vm *VM) jobRealm(handler, other Value) *Realm {
	for _, h := range [2]Value{handler, other} {
		if h.IsCallable() {
			if realm, err := vm.GetFunctionRealm(h); err == nil {
				return realm
			}
			break
		}
	}
	return vm.currentRealm
}
