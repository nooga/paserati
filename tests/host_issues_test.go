package tests

import (
	"fmt"
	"sort"
	"testing"

	"github.com/nooga/paserati/pkg/driver"
	"github.com/nooga/paserati/pkg/vm"
)

// #736: a JSDoc @import in Script-goal JS is a type-only import with no
// runtime effect; it must not be the "import outside a module" SyntaxError.
func TestJSDocImportInScriptGoal(t *testing.T) {
	p := driver.NewPaserati()
	p.SetSkipTypeCheck(true)
	src := "\"use strict\";\n/** @import { A } from \"./nope\" */\nvar r = \"ok\"; r"
	v, errs := p.RunCode(src, driver.RunOptions{Script: true, Filename: "a.cjs"})
	if len(errs) > 0 {
		t.Fatalf("unexpected error: %v", errs[0])
	}
	if v.ToString() != "ok" {
		t.Fatalf("got %q", v.ToString())
	}
	// A real import declaration is still a SyntaxError in a Script.
	_, errs = driver.NewPaserati().RunCode(`import { A } from "./nope";`, driver.RunOptions{Script: true, Filename: "b.js"})
	if len(errs) == 0 {
		t.Fatalf("expected a SyntaxError for an import statement in a Script")
	}
}

// #737: in a .js file a class gets a declare field for each `this.name =`
// assignment in its methods; that field must not run as `name = undefined`
// and wipe the base class's field.
func TestJSClassThisAssignmentKeepsInheritedField(t *testing.T) {
	p := driver.NewPaserati()
	p.SetSkipTypeCheck(true)
	src := "class Base { through = []; }\nclass G extends Base { m() { this.through = 1; } }\ntypeof new G().through"
	v, errs := p.RunCode(src, driver.RunOptions{Script: true, Filename: "r.js"})
	if len(errs) > 0 {
		t.Fatalf("unexpected error: %v", errs[0])
	}
	if v.ToString() != "object" {
		t.Fatalf("got %q, want \"object\"", v.ToString())
	}
}

// #747: importing a native module must not copy its exports into the global
// scope; only the import bindings see them.
func TestNativeModuleImportDoesNotLeakGlobals(t *testing.T) {
	p := driver.NewPaserati()
	p.SetSkipTypeCheck(true)
	p.DeclareModule("leaky", func(m *driver.ModuleBuilder) {
		m.Function("zzLeak", func(args []vm.Value) (vm.Value, error) { return vm.NumberValue(7), nil })
		m.Const("zzConst", 1)
		m.Default(2)
	})
	probe := `const r = [typeof zzLeak, typeof zzConst]; for (const k in globalThis) if (/^zz|^default$/.test(k)) r.push(k); r.join(" ")`
	run := func(src string) string {
		v, errs := p.RunCode(src, driver.RunOptions{})
		if len(errs) > 0 {
			t.Fatalf("unexpected error: %v", errs[0])
		}
		return v.ToString()
	}
	if got := run(probe); got != "undefined undefined" {
		t.Fatalf("before import: %q", got)
	}
	if got := run(`import d, { zzLeak, zzConst } from "leaky"; const used = [zzLeak(), zzConst, d].join(","); ` + probe + ` + " " + used`); got != "function number 7,1,2" {
		t.Fatalf("with import: %q", got)
	}
	if got := run(probe); got != "undefined undefined" {
		t.Fatalf("after import: %q", got)
	}
}

// #756: a Proxy (or another non-plain object) passed for a native map
// parameter is read through its traps instead of panicking the VM, and a
// throwing trap is a JS exception.
func TestNativeMapParamAcceptsProxy(t *testing.T) {
	p := driver.NewPaserati()
	p.SetSkipTypeCheck(true)
	p.DeclareModule("m", func(m *driver.ModuleBuilder) {
		m.Function("f", func(opts map[string]interface{}) (string, error) {
			keys := make([]string, 0, len(opts))
			for k := range opts {
				keys = append(keys, k)
			}
			sort.Strings(keys)
			out := ""
			for _, k := range keys {
				out += fmt.Sprintf("%s=%v;", k, opts[k])
			}
			return out, nil
		})
	})
	v, errs := p.RunCode(`import { f } from "m";
const seen = [];
const px = new Proxy({ a: 1, b: "x" }, { get(t, k, r) { seen.push(String(k)); return Reflect.get(t, k, r); } });
let threw = "no";
try { f(new Proxy({}, { ownKeys() { throw new Error("trap"); } })); } catch (e) { threw = e.message; }
[f(px), f([7]), seen.join(","), threw].join(" | ")`, driver.RunOptions{})
	if len(errs) > 0 {
		t.Fatalf("unexpected error: %v", errs[0])
	}
	if got, want := v.ToString(), "a=1;b=x; | 0=7; | a,b | trap"; got != want {
		t.Fatalf("got %q, want %q", got, want)
	}
}

// #752: a host learns when a handler is attached to a promise after it was
// reported as an unhandled rejection (Node's 'rejectionHandled').
func TestRejectionHandledHook(t *testing.T) {
	p := driver.NewPaserati()
	p.SetSkipTypeCheck(true)
	machine := p.GetVM()
	var events []string
	var reported vm.Value
	machine.SetUnhandledRejectionHandler(func(reason, promise vm.Value) {
		events = append(events, "unhandled")
		reported = promise
	})
	machine.SetRejectionHandledHandler(func(promise vm.Value) {
		same := promise.Type() == reported.Type() && promise.AsPromise() == reported.AsPromise()
		events = append(events, fmt.Sprintf("handled same=%v", same))
	})
	run := func(src string) {
		if _, errs := p.RunCode(src, driver.RunOptions{Script: true, Filename: "r.js"}); len(errs) > 0 {
			t.Fatalf("unexpected error: %v", errs[0])
		}
		machine.DrainUntilIdle()
	}
	run(`globalThis.p = Promise.reject(new Error("x"));
const q = Promise.reject(new Error("y")); q.catch(() => {}); // handled in time: no events`)
	if got := fmt.Sprint(events); got != "[unhandled]" {
		t.Fatalf("after first turn: events = %s", got)
	}
	// A later turn attaches handlers: reported once, however many.
	run(`p.catch(() => {}); p.then(null, () => {});`)
	run(`p.catch(() => {});`)
	if got := fmt.Sprint(events); got != "[unhandled handled same=true]" {
		t.Fatalf("events = %s", got)
	}
}
