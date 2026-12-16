package main

import (
	"sync"
	"time"

	"github.com/nooga/paserati/pkg/builtins"
	"github.com/nooga/paserati/pkg/driver"
	"github.com/nooga/paserati/pkg/types"
	"github.com/nooga/paserati/pkg/vm"
)

// agentHost implements the $262.agent multi-agent API (INTERPRETING.md,
// "Host-Defined Functions"). Every agent runs its source in its own VM on
// its own goroutine; agents share memory only through SharedArrayBuffers
// handed to them by broadcast, whose data block all the agents' buffer
// objects wrap.
type agentHost struct {
	start time.Time

	mu      sync.Mutex
	agents  []*agentWorker
	reports []string
	stopped bool
	wg      sync.WaitGroup
}

type broadcastMsg struct {
	sab *vm.SharedArrayBufferObject
	num float64
	ack chan struct{} // closed when the agent takes the message
}

type agentWorker struct {
	host  *agentHost
	inbox chan broadcastMsg
	quit  chan struct{}
	done  chan struct{}
	pas   *driver.Paserati // set under host.mu once created
}

func newAgentHost() *agentHost {
	return &agentHost{start: time.Now()}
}

func (h *agentHost) monotonicNow() float64 {
	return float64(time.Since(h.start)) / float64(time.Millisecond)
}

// startAgent runs src in a new agent.
func (h *agentHost) startAgent(src string) {
	h.mu.Lock()
	defer h.mu.Unlock()
	if h.stopped {
		return
	}
	w := &agentWorker{
		host:  h,
		inbox: make(chan broadcastMsg, 4),
		quit:  make(chan struct{}),
		done:  make(chan struct{}),
	}
	h.agents = append(h.agents, w)
	h.wg.Add(1)
	go w.run(src)
}

func (w *agentWorker) run(src string) {
	h := w.host
	defer h.wg.Done()
	defer close(w.done)
	defer func() { _ = recover() }() // an agent crash must not take the runner down

	var callback vm.Value = vm.Undefined
	init := &agentInitializer{host: h, worker: w, onReceive: func(cb vm.Value) { callback = cb }}
	pas := driver.NewPaseratiWithInitializers(append(builtins.GetStandardInitializers(), init))
	pas.SetSkipTypeCheck(true)
	defer func() {
		// stopAll cancels through w.pas; it must not race the teardown.
		h.mu.Lock()
		w.pas = nil
		h.mu.Unlock()
		pas.Cleanup()
	}()

	h.mu.Lock()
	if h.stopped {
		h.mu.Unlock()
		return
	}
	w.pas = pas
	h.mu.Unlock()

	if _, ok := runStage(pas, src, ""); !ok || !callback.IsCallable() {
		return
	}
	var msg broadcastMsg
	select {
	case msg = <-w.inbox:
		close(msg.ack)
	case <-w.quit:
		return
	}
	v := pas.GetVM()
	_, _ = v.Call(callback, vm.Undefined, []vm.Value{vm.NewSharedArrayBufferSharing(msg.sab), vm.Number(msg.num)})
	v.DrainUntilIdle()
}

// broadcast hands sab to every agent started so far and returns once each
// live agent has taken it (or the calling VM is cancelled).
func (h *agentHost) broadcast(caller *vm.VM, sab *vm.SharedArrayBufferObject, num float64) {
	h.mu.Lock()
	agents := append([]*agentWorker(nil), h.agents...)
	h.mu.Unlock()
	ticker := time.NewTicker(10 * time.Millisecond)
	defer ticker.Stop()
	for _, w := range agents {
		msg := broadcastMsg{sab: sab, num: num, ack: make(chan struct{})}
		select {
		case w.inbox <- msg:
		case <-w.done:
			continue
		}
	wait:
		for {
			select {
			case <-msg.ack:
				break wait
			case <-w.done:
				break wait
			case <-ticker.C:
				if caller.CheckCancelled() != nil {
					return
				}
			}
		}
	}
}

func (h *agentHost) report(s string) {
	h.mu.Lock()
	h.reports = append(h.reports, s)
	h.mu.Unlock()
}

func (h *agentHost) getReport() (string, bool) {
	h.mu.Lock()
	defer h.mu.Unlock()
	if len(h.reports) == 0 {
		return "", false
	}
	r := h.reports[0]
	h.reports = h.reports[1:]
	return r, true
}

// stopAll cancels every agent and waits briefly for them to exit; a test's
// agents must not outlive it.
func (h *agentHost) stopAll() {
	h.mu.Lock()
	if h.stopped {
		h.mu.Unlock()
		return
	}
	h.stopped = true
	agents := h.agents
	for _, w := range agents {
		close(w.quit)
		if w.pas != nil {
			w.pas.CancelVM()
		}
	}
	h.mu.Unlock()
	if len(agents) == 0 {
		return
	}
	finished := make(chan struct{})
	go func() {
		h.wg.Wait()
		close(finished)
	}()
	select {
	case <-finished:
	case <-time.After(2 * time.Second):
	}
}

// sleepMs sleeps for ms milliseconds, waking early if v is cancelled.
func sleepMs(v *vm.VM, ms float64) {
	if !(ms > 0) {
		return
	}
	deadline := time.Now().Add(time.Duration(ms * float64(time.Millisecond)))
	for {
		left := time.Until(deadline)
		if left <= 0 || v.CheckCancelled() != nil {
			return
		}
		if left > 20*time.Millisecond {
			left = 20 * time.Millisecond
		}
		time.Sleep(left)
	}
}

// installMainAgentAPI adds the main thread's half of $262.agent to obj.
func (h *agentHost) installMainAgentAPI(v *vm.VM, agent *vm.PlainObject) {
	agent.SetOwn("start", vm.NewNativeFunctionWithProps(1, false, "start", func(args []vm.Value) (vm.Value, error) {
		if len(args) > 0 {
			h.startAgent(args[0].ToString())
		}
		return vm.Undefined, nil
	}))
	agent.SetOwn("broadcast", vm.NewNativeFunctionWithProps(2, false, "broadcast", func(args []vm.Value) (vm.Value, error) {
		if len(args) == 0 {
			return vm.Undefined, v.NewTypeError("broadcast requires a SharedArrayBuffer")
		}
		sab := args[0].AsSharedArrayBuffer()
		if args[0].Type() != vm.TypeSharedArrayBuffer || sab == nil {
			return vm.Undefined, v.NewTypeError("broadcast requires a SharedArrayBuffer")
		}
		num := 0.0
		if len(args) > 1 {
			num = args[1].ToFloat()
		}
		h.broadcast(v, sab, num)
		return vm.Undefined, nil
	}))
	agent.SetOwn("getReport", vm.NewNativeFunctionWithProps(0, false, "getReport", func(args []vm.Value) (vm.Value, error) {
		if r, ok := h.getReport(); ok {
			return vm.NewString(r), nil
		}
		return vm.Null, nil
	}))
	h.installCommon(v, agent)
}

// installCommon adds the functions both the main thread and agents have.
func (h *agentHost) installCommon(v *vm.VM, agent *vm.PlainObject) {
	agent.SetOwn("sleep", vm.NewNativeFunctionWithProps(1, false, "sleep", func(args []vm.Value) (vm.Value, error) {
		if len(args) > 0 {
			sleepMs(v, args[0].ToFloat())
		}
		return vm.Undefined, nil
	}))
	agent.SetOwn("monotonicNow", vm.NewNativeFunctionWithProps(0, false, "monotonicNow", func(args []vm.Value) (vm.Value, error) {
		return vm.Number(h.monotonicNow()), nil
	}))
}

// agentInitializer provides an agent's globals: $262.agent with
// receiveBroadcast, report, leaving, sleep and monotonicNow, plus print.
type agentInitializer struct {
	host      *agentHost
	worker    *agentWorker
	onReceive func(vm.Value)
}

func (a *agentInitializer) Name() string  { return "Test262Agent" }
func (a *agentInitializer) Priority() int { return 1000 }

func (a *agentInitializer) InitTypes(ctx *builtins.TypeContext) error {
	if err := ctx.DefineGlobal("$262", types.Any); err != nil {
		return err
	}
	return ctx.DefineGlobal("print", types.NewVariadicFunction([]types.Type{}, types.Undefined, &types.ArrayType{ElementType: types.Any}))
}

func (a *agentInitializer) InitRuntime(ctx *builtins.RuntimeContext) error {
	v := ctx.VM
	h := a.host
	agent := vm.NewObject(v.ObjectPrototype).AsPlainObject()
	agent.SetOwn("receiveBroadcast", vm.NewNativeFunctionWithProps(1, false, "receiveBroadcast", func(args []vm.Value) (vm.Value, error) {
		if len(args) > 0 {
			a.onReceive(args[0])
		}
		return vm.Undefined, nil
	}))
	agent.SetOwn("report", vm.NewNativeFunctionWithProps(1, false, "report", func(args []vm.Value) (vm.Value, error) {
		s := "undefined"
		if len(args) > 0 {
			s = args[0].ToString()
		}
		h.report(s)
		return vm.Undefined, nil
	}))
	agent.SetOwn("leaving", vm.NewNativeFunctionWithProps(0, false, "leaving", func(args []vm.Value) (vm.Value, error) {
		return vm.Undefined, nil
	}))
	h.installCommon(v, agent)

	obj262 := vm.NewObject(v.ObjectPrototype).AsPlainObject()
	obj262.SetOwn("agent", vm.NewValueFromPlainObject(agent))
	if err := ctx.DefineGlobal("$262", vm.NewValueFromPlainObject(obj262)); err != nil {
		return err
	}
	return ctx.DefineGlobal("print", vm.NewNativeFunctionWithProps(0, true, "print", func(args []vm.Value) (vm.Value, error) {
		return vm.Undefined, nil
	}))
}
