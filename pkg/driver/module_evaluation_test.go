package driver

import (
	"strings"
	"testing"

	"github.com/nooga/paserati/pkg/errors"
	"github.com/nooga/paserati/pkg/vm"
)

// Module evaluation with top-level await (#791) and what import() rejects
// with (#790). The expected logs are Node's.

// runModuleLog runs entry in a session with mods; its modules report through
// log(...). It returns the log once the event loop is idle.
func runModuleLog(t *testing.T, mods map[string]string, entry string) (string, []errors.PaseratiError) {
	t.Helper()
	p := newModuleSession(t, mods)
	p.SetSkipTypeCheck(true)
	var lines []string
	p.vmInstance.GlobalObject.SetOwn("log", vm.NewNativeFunction(0, true, "log", func(args []vm.Value) (vm.Value, error) {
		parts := make([]string, len(args))
		for i, a := range args {
			parts[i] = a.ToString()
		}
		lines = append(lines, strings.Join(parts, " "))
		return vm.Undefined, nil
	}))
	_, errs := p.RunCode(entry, RunOptions{ModuleName: "/entry.js", Filename: "/entry.js"})
	p.vmInstance.DrainUntilIdle()
	return strings.Join(lines, ", "), errs
}

func TestModuleEvaluationOrder(t *testing.T) {
	tests := []struct {
		name, entry, want string
		mods              map[string]string
	}{
		{
			name: "import of a module that waits returns at once",
			mods: map[string]string{"gated": `export const v = await globalThis.gate;`},
			entry: `let open; globalThis.gate = new Promise((r) => (open = r));
				const p = import("gated"); log("pending"); open(5); log((await p).v);`,
			want: "pending, 5",
		},
		{
			name: "a module that never settles blocks nobody else",
			mods: map[string]string{"never": `await new Promise(() => {});`, "other": `export default 1;`},
			entry: `import("never").then(() => log("no"), () => log("no"));
				log((await import("other")).default);`,
			want: "1",
		},
		{
			name: "siblings do not wait for each other, importers do",
			mods: map[string]string{
				"a":    `log("a"); await 0; log("a end");`,
				"b":    `import "a"; log("b");`,
				"c":    `log("c"); await 0; await 0; log("c end");`,
				"sync": `log("sync");`,
			},
			entry: `import "b"; import "c"; import "sync"; log("main");`,
			want:  "a, c, sync, a end, b, c end, main",
		},
		{
			name: "importers of one dependency run in the order they were found",
			mods: map[string]string{
				"dep": `await 0; log("dep");`,
				"x":   `import "dep"; log("x");`,
				"y":   `import "dep"; log("y"); await 0; log("y end");`,
				"z":   `import "x"; import "dep"; log("z");`,
			},
			entry: `import "z"; import "y"; log("main");`,
			want:  "dep, x, z, y, y end, main",
		},
		{
			name: "a cycle is waited for as a whole",
			mods: map[string]string{
				"c1":    `import { y } from "c2"; log("c1", y); await 0; export const x = y + 1; log("c1 end");`,
				"c2":    `import * as c1 from "c1"; log("c2"); await 0; export const y = 1; log("c2 end");`,
				"after": `import { y } from "c2"; import { x } from "c1"; log("after", x, y);`,
			},
			entry: `await import("c1"); await import("after"); log("main");`,
			want:  "c2, c2 end, c1 1, c1 end, after 2 1, main",
		},
		{
			name:  "a module body's last expression is not awaited",
			mods:  map[string]string{"m": `await 0; ({ then() { log("adopted"); } });`},
			entry: `await import("m"); log("main");`,
			want:  "main",
		},
		{
			name: "a module can import the entry back",
			mods: map[string]string{"back": `export const ns = Promise.resolve().then(() => import("/entry.js"));`},
			entry: `import { ns } from "back"; export let x = 1; log("entry"); await 0; x = 2;
				ns.then((n) => log("ns", n.x));`,
			want: "entry, ns 2",
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got, errs := runModuleLog(t, tt.mods, tt.entry)
			if len(errs) > 0 {
				t.Fatal(errs)
			}
			if got != tt.want {
				t.Errorf("got  %s\nwant %s", got, tt.want)
			}
		})
	}
}

func TestImportRejectsWithThrownValue(t *testing.T) {
	mods := map[string]string{
		"throws":    `class E extends Error {} globalThis.E = E; log("run"); throw (globalThis.first = new E("boom"));`,
		"via":       `import "throws"; log("not reached");`,
		"via2":      `import "via"; log("not reached");`,
		"undef":     `throw undefined;`,
		"viaUndef":  `import "undef";`,
		"nul":       `throw null;`,
		"late":      `await 0; throw 7;`,
		"viaLate":   `import "late"; log("not reached");`,
		"waits":     `import "slow"; import "late"; log("not reached");`,
		"slow":      `await 0; await 0; await 0; log("slow end");`,
		"badExport": `import { nothing } from "slow";`,
	}
	got, errs := runModuleLog(t, mods, `
		const outcome = (s) => import(s).then(() => "ok", (e) => e);
		for (const s of ["throws", "via", "via2", "throws"]) log(s, (await outcome(s)) === first);
		for (const s of ["undef", "viaUndef", "nul", "late", "viaLate", "waits", "late"]) log(s, String(await outcome(s)));
		log((await outcome("badExport")) instanceof SyntaxError);
		await 0; await 0; await 0;
	`)
	if len(errs) > 0 {
		t.Fatal(errs)
	}
	want := "run, throws true, via true, via2 true, throws true, undef undefined, viaUndef undefined, nul null, " +
		"late 7, viaLate 7, waits 7, late 7, true, slow end"
	// Where "slow end" falls depends on job counts nobody should rely on.
	strip := func(s string) string { return strings.Replace(s, ", slow end", "", 1) }
	if strip(got) != strip(want) || !strings.Contains(got, "slow end") {
		t.Errorf("got  %s\nwant %s", got, want)
	}
}

// A failure anywhere in the entry's graph, sync or not, ends the run with the
// thrown value, and the entry's own code never starts.
func TestEntryFailsWithDependency(t *testing.T) {
	for name, dep := range map[string]string{
		"sync":  `throw new RangeError("boom");`,
		"async": `await 0; throw new RangeError("boom");`,
	} {
		t.Run(name, func(t *testing.T) {
			got, errs := runModuleLog(t, map[string]string{"dep": dep, "via": `import "dep";`}, `log("entry"); import "via";`)
			if got != "" {
				t.Errorf("entry ran: %s", got)
			}
			if len(errs) != 1 || !strings.Contains(errs[0].Error(), "RangeError: boom") {
				t.Fatalf("errors: %v", errs)
			}
			thrown, ok := errs[0].(*errors.RuntimeError).Thrown.(vm.Value)
			if !ok || !thrown.IsObject() {
				t.Errorf("no thrown value on %#v", errs[0])
			}
		})
	}
}

func TestEntryWaitsForNothing(t *testing.T) {
	_, errs := runModuleLog(t, map[string]string{"never": `await new Promise(() => {});`}, `import "never"; log("entry");`)
	if len(errs) != 1 || !strings.Contains(errs[0].Error(), "Top-level await") {
		t.Fatalf("errors: %v", errs)
	}
}

// RunModuleWithValue's module is the one its dependencies import.
func TestRunModuleWithValueRunsOnce(t *testing.T) {
	p := newModuleSession(t, map[string]string{
		"main": `import "back"; globalThis.runs = (globalThis.runs || 0) + 1; await 0; export const x = 3;`,
		"back": `globalThis.seen = Promise.resolve().then(() => import("main"));`,
	})
	p.SetSkipTypeCheck(true)
	if _, _, errs := p.RunModuleWithValue("main"); len(errs) > 0 {
		t.Fatal(errs)
	}
	v, errs := p.RunCode(`(await seen).x + "/" + runs`, RunOptions{ModuleName: "/check.js"})
	if len(errs) > 0 {
		t.Fatal(errs)
	}
	if v.ToString() != "3/1" {
		t.Errorf("got %s, want 3/1", v.ToString())
	}
}

// Module code resumes in the realm it belongs to, whichever realm is current
// when the promise it waits for settles.
func TestPendingModuleResumesInItsRealm(t *testing.T) {
	p := newModuleSession(t, map[string]string{
		"dep": `await globalThis.gate; globalThis.where = "dep:" + globalThis.name;`,
		"top": `import "dep"; export const got = globalThis.where + "/" + globalThis.name;`,
	})
	p.SetSkipTypeCheck(true)
	run := func(c *Context, name, src string) string {
		t.Helper()
		v, errs := c.RunCode(src, RunOptions{ModuleName: name, Filename: name})
		if len(errs) > 0 {
			t.Fatal(errs)
		}
		return v.ToString()
	}
	a, _ := p.NewContext()
	b, _ := p.NewContext()
	run(a, "/a.js", `globalThis.name = "A"; globalThis.gate = new Promise((r) => (globalThis.open = r));
		globalThis.result = "pending"; import("top").then((ns) => { globalThis.result = ns.got; }); 0`)
	if got := run(a, "/a2.js", `result`); got != "pending" {
		t.Fatalf("before: %s", got)
	}
	open, ok := a.Realm().GlobalObject.GetOwn("open")
	if !ok {
		t.Fatal("no resolver in realm a")
	}
	b.SetGlobal("open", open)
	run(b, "/b.js", `globalThis.name = "B"; open(1); 0`)
	if got := run(a, "/a3.js", `result`); got != "dep:A/A" {
		t.Errorf("got %s, want dep:A/A", got)
	}
}

// Hosts build a synchronous require() of a module on import(): when nothing in
// the graph waits, the promise is settled as soon as they have it.
func TestImportSettlesAtOnceWithoutAwait(t *testing.T) {
	p := newModuleSession(t, map[string]string{
		"plain":   `export const v: number = 1;`,
		"fails":   `throw new Error("no");`,
		"waiting": `await new Promise<void>((r) => setTimeout(r, 1)); export const v: number = 1;`,
	})
	p.SetSkipTypeCheck(true)
	importer, errs := p.RunScript(`(function (s) { return import(s); })`, "/require.js")
	if len(errs) > 0 {
		t.Fatal(errs)
	}
	for name, want := range map[string]vm.PromiseState{
		"plain": vm.PromiseFulfilled, "fails": vm.PromiseRejected, "waiting": vm.PromisePending,
	} {
		promise, err := p.GetVM().Call(importer, vm.Undefined, []vm.Value{vm.NewString(name)})
		if err != nil {
			t.Fatal(err)
		}
		if got := promise.AsPromise().GetState(); got != want {
			t.Errorf("%s: state %v, want %v", name, got, want)
		}
	}
}

// TestImportsInJobs: a host can have import() run a module in a job, as the
// standard has it, and still evaluate one at once itself (#799).
func TestImportsInJobs(t *testing.T) {
	p := newModuleSession(t, map[string]string{
		"m":       `log("m runs"); export const v = 1;`,
		"n":       `import("m"); log("n runs"); export const v = 2;`,
		"fails":   `throw new Error("no");`,
		"waiting": `await 0; export const v = 1;`,
	})
	p.SetSkipTypeCheck(true)
	var lines []string
	p.vmInstance.GlobalObject.SetOwn("log", vm.NewNativeFunction(1, false, "log", func(args []vm.Value) (vm.Value, error) {
		lines = append(lines, args[0].ToString())
		return vm.Undefined, nil
	}))
	p.vmInstance.EvaluateImportsInJobs(true)
	p.vmInstance.GlobalObject.SetOwn("require", vm.NewNativeFunction(1, false, "require", func(args []vm.Value) (vm.Value, error) {
		promise := p.vmInstance.ImportNow(args[0].ToString(), "").AsPromise()
		switch promise.GetState() {
		case vm.PromiseFulfilled:
			return promise.Result, nil
		case vm.PromiseRejected:
			return vm.Undefined, p.vmInstance.NewExceptionError(promise.Result)
		}
		return vm.NewString("waiting"), nil
	}))
	_, errs := p.RunCode(`
		log("require " + require("n").v);
		const p = import("m");
		log("after import()");
		Promise.resolve().then(() => log("tick"));
		log("m " + (await p).v);
		try { require("fails"); } catch (e) { log(e.message); }
		log(await import("fails").catch((e) => e.message));
		log(require("waiting"));
		log((await import("waiting")).v);
	`, RunOptions{ModuleName: "/entry.js", Filename: "/entry.js"})
	if len(errs) > 0 {
		t.Fatal(errs)
	}
	want := "n runs, require 2, after import(), m runs, tick, m 1, no, no, waiting, 1"
	if got := strings.Join(lines, ", "); got != want {
		t.Errorf("got  %s\nwant %s", got, want)
	}
}
