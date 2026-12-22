package driver

import (
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/nooga/paserati/pkg/builtins"
	"github.com/nooga/paserati/pkg/runtime"
	"github.com/nooga/paserati/pkg/vm"
)

// interruptHost is a VM whose scripts can call
//
//	limited(src, drain)  runs src as a script and stops it after 30 ms
//	stop()               interrupts the innermost limited run at once
//	log(x)
type interruptHost struct {
	p     *Paserati
	log   []string
	stops []func(error)
}

func newInterruptHost(t *testing.T) *interruptHost {
	t.Helper()
	h := &interruptHost{p: NewPaserati()}
	t.Cleanup(h.p.Cleanup)
	h.p.SetIgnoreTypeErrors(true)
	m := h.p.GetVM()
	main := m.CurrentRealm()
	main.GlobalObject.SetOwn("log", vm.NewNativeFunction(1, false, "log", func(args []vm.Value) (vm.Value, error) {
		h.log = append(h.log, args[0].ToString())
		return vm.Undefined, nil
	}))
	main.GlobalObject.SetOwn("stop", vm.NewNativeFunction(0, false, "stop", func([]vm.Value) (vm.Value, error) {
		h.stops[len(h.stops)-1](errors.New("stopped"))
		return vm.Undefined, nil
	}))
	main.GlobalObject.SetOwn("limited", vm.NewNativeFunction(2, false, "limited", func(args []vm.Value) (vm.Value, error) {
		interrupt, pop := m.PushInterrupt()
		h.stops = append(h.stops, interrupt)
		timer := time.AfterFunc(30*time.Millisecond, func() { interrupt(errors.New("timed out")) })
		v, errs := h.p.RunScript(args[0].ToString(), "limited.js")
		if len(args) > 1 && args[1].IsTruthy() {
			m.DrainMicrotasks()
		}
		timer.Stop()
		h.stops = h.stops[:len(h.stops)-1]
		if err := pop(); err != nil {
			return vm.Undefined, err
		}
		if len(errs) > 0 {
			var thrown vm.ExceptionError
			if errors.As(errs[0], &thrown) {
				return vm.Undefined, thrown
			}
			return vm.Undefined, errs[0]
		}
		return v, nil
	}))
	return h
}

// run evaluates src, lets the event loop finish and returns the log.
func (h *interruptHost) run(t *testing.T, src string) string {
	t.Helper()
	h.log = nil
	done := make(chan struct{})
	defer close(done)
	go func() { // rather than hang for good
		select {
		case <-done:
		case <-time.After(20 * time.Second):
			h.p.GetVM().Cancel()
		}
	}()
	if _, errs := h.p.RunScript(src, "main.js"); len(errs) > 0 {
		h.log = append(h.log, "failed: "+errs[0].Error())
	}
	h.p.GetVM().DrainUntilIdle()
	return strings.Join(h.log, "|")
}

func TestInterruptStopsOneRun(t *testing.T) {
	const try = `try { log(limited(src, drain)) } catch (e) { log("caught " + e.message) }; log("on"); drain = undefined`
	for _, c := range []struct{ name, src, want string }{
		{"no interrupt", `src = "1 + 1"`, "2|on"},
		{"exception", `src = "throw Error('own')"`, "caught own|on"},
		{"loop", `src = "while (true) {}"`, "caught timed out|on"},
		{"catch and finally", `src = "for (;;) { try { while (true) {} } catch (e) { log('inner catch') } finally { log('inner finally') } }"`, "caught timed out|on"},
		{"in a finally block", `src = "try { throw 1 } finally { while (true) {} }"`, "caught timed out|on"},
		{"function from outside", `globalThis.spin = () => { try { for (;;); } finally { log("no") } }; src = "try { spin() } catch { log('no') }"`, "caught timed out|on"},
		{"recursion", `src = "function f(n) { if (n) f(n - 1); else for (;;); } f(50)"`, "caught timed out|on"},
		{"callback of a native", `src = "for (;;) try { [1, 2, 3].forEach(() => { for (;;); }) } catch { log('no') }"`, "caught timed out|on"},
		{"sort", `src = "[3, 2, 1].sort(() => { for (;;); })"`, "caught timed out|on"},
		{"replace", `src = "'aaa'.replace(/a/g, () => { for (;;); })"`, "caught timed out|on"},
		{"toString", "src = '`${{ toString() { for (;;); } }}`'", "caught timed out|on"},
		{"getter", `src = "({ get x() { for (;;); } }).x"`, "caught timed out|on"},
		{"proxy", `src = "new Proxy({}, { get() { for (;;); } }).x"`, "caught timed out|on"},
		{"constructor", `src = "class A { constructor() { for (;;); } } class B extends A {} new B"`, "caught timed out|on"},
		{"generator", `src = "function* g() { try { for (;;); } finally { log('no') } } for (const x of g());"`, "caught timed out|on"},
		{"iterator is not closed", `src = "for (const x of { [Symbol.iterator]: () => ({ next: () => ({ value: 1 }), return() { log('no') } }) });"`, "caught timed out|on"},
		{"destructuring", `src = "const it = { [Symbol.iterator]: () => ({ next() { for (;;); }, return() { log('no') } }) }; [a] = it"`, "caught timed out|on"},
		{"eval", `src = "eval('for (;;);')"`, "caught timed out|on"},
		{"native loop", `src = "Array.prototype.indexOf.call({ length: 2 ** 53 - 1 }, 1)"`, "caught timed out|on"},
		{"Atomics.wait", `src = "Atomics.wait(new Int32Array(new SharedArrayBuffer(4)), 0, 0)"`, "caught timed out|on"},
		{"from a native", `src = "try { stop(); log('no') } catch { log('no') } finally { log('no') }"`, "caught stopped|on"},
		{"nested, inner stopped", `src = "try { limited('stop(); 1') } catch (e) { log('outer script caught ' + e.message) } 5"`, "outer script caught stopped|5|on"},
		{"nested, outer stopped", `src = "const t = Date.now(); while (Date.now() < t + 25); try { limited('for (;;);') } catch { log('no') }"`, "caught timed out|on"},
		{"async function", `src = "async function f() { for (;;); } f().catch(() => log('no'))"`, "caught timed out|on"},
		{"waiting async function", `drain = 1; src = "async function f() { await 0; for (;;); } async function g() { try { await f() } catch { log('no') } finally { log('no') } } g(); 0"`, "caught timed out|on"},
		{"then", `drain = 1; src = "Promise.resolve().then(() => { for (;;); }).then(() => log('no'), () => log('no')); 0"`, "caught timed out|on"},
		{"thenable", `drain = 1; src = "Promise.resolve({ then() { for (;;); } }).catch(() => log('no')); 0"`, "caught timed out|on"},
		{"async generator", `drain = 1; src = "async function* g() { await 0; for (;;); } (async () => { const i = g(); i.next().catch(() => log('no')); await i.next(); log('no') })(); 0"`, "caught timed out|on"},
		{"jobs of others go on", `drain = 1; Promise.resolve().then(() => { for (const t = Date.now(); Date.now() < t + 5;); log("A") }); src = "Promise.resolve().then(() => stop()); 0"; Promise.resolve().then(() => log("B"))`, "A|B|caught stopped|on"},
		{"jobs of others left over", `drain = 1; Promise.resolve().then(() => stop()); Promise.resolve().then(() => log("B")).then(() => log("C")); src = "0"`, "caught stopped|on|B|C"},
	} {
		t.Run(c.name, func(t *testing.T) {
			h := newInterruptHost(t)
			start := time.Now()
			if got := h.run(t, "var src, drain;"+c.src+";"+try); got != c.want {
				t.Errorf("got  %s\nwant %s", got, c.want)
			}
			if took := time.Since(start); took > 5*time.Second {
				t.Errorf("took %v", took)
			}
			// The VM is as good as new.
			if got := h.run(t, `try { try { throw 1 } finally { log("f") } } catch (e) { log(e) }; (async () => { try { await Promise.reject(2) } catch (e) { log(e) } })(); src = "3"; `+try); got != "f|1|3|on|2" {
				t.Errorf("afterwards: %s", got)
			}
		})
	}
}

// Without a program around it, the run itself reports the error, and
// interrupting is over with pop.
func TestInterruptTopLevelRun(t *testing.T) {
	p := NewPaserati()
	defer p.Cleanup()
	p.SetIgnoreTypeErrors(true)
	m := p.GetVM()
	thrown := m.NewExceptionError(vm.NewString("mine"))

	interrupt, pop := m.PushInterrupt()
	time.AfterFunc(20*time.Millisecond, func() { interrupt(thrown); interrupt(errors.New("second")) })
	_, errs := p.RunScript(`try { while (true) {} } catch {}`, "a.js")
	if len(errs) == 0 || !strings.Contains(errs[0].Error(), "mine") {
		t.Errorf("errors %v", errs)
	}
	if err := pop(); err != thrown {
		t.Errorf("pop() = %v", err)
	}
	interrupt(errors.New("late"))
	if v, errs := p.RunScript(`1 + 1`, "b.js"); len(errs) > 0 || v.ToString() != "2" {
		t.Errorf("next run: %v %v", v.Inspect(), errs)
	}

	_, pop = m.PushInterrupt()
	if v, errs := p.RunScript(`1 + 1`, "c.js"); len(errs) > 0 || v.ToString() != "2" || pop() != nil {
		t.Errorf("run not interrupted: %v %v", v.Inspect(), errs)
	}

	// Cancel is for good, also within a scope.
	_, pop = m.PushInterrupt()
	time.AfterFunc(10*time.Millisecond, m.Cancel)
	_, errs = p.RunScript(`while (true) {}`, "d.js")
	_ = pop()
	_, again := p.RunScript(`1 + 1`, "e.js")
	if len(errs) == 0 || len(again) == 0 || !strings.Contains(again[0].Error(), "cancelled") {
		t.Errorf("Cancel: %v, then %v", errs, again)
	}
}

// A module's top-level await waits in Go for the event loop.
func TestInterruptWakesTopLevelAwait(t *testing.T) {
	p := NewPaseratiWithInitializers(append(builtins.GetStandardInitializers(), NewHostTimerInitializer()))
	defer p.Cleanup()
	p.SetIgnoreTypeErrors(true)
	interrupt, pop := p.GetVM().PushInterrupt()
	time.AfterFunc(30*time.Millisecond, func() { interrupt(errors.New("timed out")) })
	start := time.Now()
	_, errs := p.RunString(`await new Promise(r => setTimeout(r, 15000));`)
	if err := pop(); err == nil || len(errs) == 0 || !strings.Contains(errs[0].Error(), "timed out") {
		t.Errorf("pop() = %v, errors %v", err, errs)
	}
	if took := time.Since(start); took > 5*time.Second {
		t.Errorf("took %v", took)
	}
}

// queueHost adds a second realm with its own microtask queue (#804): its
// scripts are run by inner(src), and the main program sees its global object
// as innerGlobal.
func newQueueHost(t *testing.T) *interruptHost {
	h := newInterruptHost(t)
	m := h.p.GetVM()
	main := m.CurrentRealm()
	r := m.CreateRealm()
	r.Microtasks = runtime.NewMicrotaskQueue()
	if err := h.p.InitializeRealmBuiltins(r, builtins.GetStandardInitializers()); err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"log", "stop"} {
		v, _ := main.GlobalObject.GetOwn(name)
		v.AsNativeFunction().HomeRealm = main // as a handler its job is the main realm's
		r.GlobalObject.SetOwn(name, v)
	}
	main.GlobalObject.SetOwn("innerGlobal", vm.NewValueFromPlainObject(r.GlobalObject))
	main.GlobalObject.SetOwn("inner", vm.NewNativeFunction(1, false, "inner", func(args []vm.Value) (v vm.Value, err error) {
		interrupt, pop := m.PushInterrupt()
		h.stops = append(h.stops, interrupt)
		timer := time.AfterFunc(50*time.Millisecond, func() { interrupt(errors.New("timed out")) })
		m.WithRealm(r, func() {
			res, errs := h.p.RunScript(args[0].ToString(), "inner.js")
			if v = res; len(errs) > 0 {
				err = errs[0]
			}
		})
		m.DrainMicrotasksOf(r)
		timer.Stop()
		h.stops = h.stops[:len(h.stops)-1]
		if stopped := pop(); stopped != nil {
			err = stopped
		}
		return v, err
	}))
	return h
}

// What is wanted is what Node prints with microtaskMode: "afterEvaluate".
func TestRealmMicrotaskQueue(t *testing.T) {
	for _, c := range []struct{ name, src, want string }{
		{"own jobs first", `Promise.resolve().then(() => log("outer job")); inner("Promise.resolve().then(() => log('inner job'))"); log("after")`, "inner job|after|outer job"},
		{"jobs that queue jobs", `inner("(async () => { for (let i = 0; i < 3; i++) { await 0; log(i) } })(); log('sync')"); log("after")`, "sync|0|1|2|after"},
		{"queueMicrotask", `queueMicrotask(() => log("outer")); inner("queueMicrotask(() => log('inner'))"); log("after")`, "inner|after|outer"},
		{"thenable", `inner("Promise.resolve({ then(f) { log('then'); f(1) } }).then(log)"); log("after")`, "then|after|1"},
		{"async generator", `inner("(async () => { for await (const x of (async function* () { yield 1; yield 2 })()) log(x) })()"); log("after")`, "1|2|after"},
		{"settled from outside", `inner("globalThis.p = new Promise(r => { globalThis.r = r }); p.then(() => log('inner'))"); innerGlobal.r(1); log("after"); queueMicrotask(() => { log("outer"); inner("log('run')") })`, "after|outer|run|inner"},
		{"handler from outside", `inner("globalThis.p = Promise.resolve(1)"); innerGlobal.p.then(() => log("outer handler")); log("after")`, "after|outer handler"},
		{"handler from inside", `inner("globalThis.f = () => log('inner handler')"); Promise.resolve().then(innerGlobal.f); log("after"); queueMicrotask(() => { log("outer"); inner("0") })`, "after|outer|inner handler"},
		{"endless jobs", `try { inner("(async () => { for (;;) await 0 })(); 0") } catch (e) { log(e.message) } log("after")`, "timed out|after"},
		{"stopped", `try { inner("Promise.resolve().then(() => { for (;;); }); Promise.resolve().then(() => log('no'))") } catch (e) { log(e.message) } inner("log('next')")`, "timed out|next"},
	} {
		t.Run(c.name, func(t *testing.T) {
			if got := newQueueHost(t).run(t, c.src); got != c.want {
				t.Errorf("got  %s\nwant %s", got, c.want)
			}
		})
	}
}
