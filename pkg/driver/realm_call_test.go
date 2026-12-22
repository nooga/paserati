package driver

import (
	"testing"

	"github.com/nooga/paserati/pkg/vm"
)

// A function runs in the realm it was created in, whichever realm calls it
// (paserati#784): it sees its own module's top-level bindings, its own globals
// and its own intrinsics.
func TestCallRunsInFunctionRealm(t *testing.T) {
	p := newModuleSession(t, map[string]string{
		"m": `
let hidden = 42;
class Made { v = hidden; arr = []; constructor(public n: any) {} }
class Derived extends Made { constructor(n: any) { super(n); } }
function* counter() { yield hidden; yield hidden + 1; }
export const api: any = {
  read() { return hidden; },
  write(v: any) { hidden = v; return hidden; },
  isArray(): any { return [] instanceof Array && new Map() instanceof Map && ({}) instanceof Object; },
  throws() { throw new TypeError("from m"); },
  nativeThrows(): any { try { (null as any).x; } catch (e) { return e instanceof TypeError; } },
  counter,
  Made,
  Derived,
  async later() { const a = hidden; await null; return a === hidden && [] instanceof Array; },
  async *agen() { yield hidden; await null; yield hidden + 1; },
  callback(f: any) { return f() + hidden; },
  adder(n: any) { return () => hidden + n; },
  sum(...rest: any[]) { return rest.reduce((a: any, b: any) => a + b, hidden); },
  marker() { return typeof (globalThis as any).inner; },
};`,
	})
	apiVal, errs := p.RunCode(`import { api } from "m"; api;`, RunOptions{ModuleName: "/main.ts", Filename: "/main.ts"})
	if len(errs) > 0 {
		t.Fatal(errs)
	}
	c, err := p.NewContext()
	if err != nil {
		t.Fatal(err)
	}
	c.SetGlobal("api", apiVal)
	p.SetIgnoreTypeErrors(true)

	for i, tc := range []struct{ name, src, want string }{
		{"read", `api.read()`, "42"},
		{"write", `api.write(43) + api.read() + api.write(42)`, "128"},
		{"intrinsics", `api.isArray()`, "true"},
		{"own intrinsics afterwards", `api.read(); [] instanceof Array && !(api.adder(1) instanceof Function)`, "true"},
		{"globals", `globalThis.inner = 1; api.marker() + typeof inner`, "undefinednumber"},
		{"throw", `let r; try { api.throws(); } catch (e) { r = e.message + (e instanceof TypeError); } r + [].concat(1).length`, "from mfalse1"},
		{"native throw", `api.nativeThrows()`, "true"},
		{"uncaught by callee, finally", `let log = ""; try { try { api.throws(); } finally { log += "f"; } } catch (e) { log += "c"; } log`, "fc"},
		{"generator", `[...api.counter()].join()`, "42,43"},
		{"generator methods", `const g = api.counter(); g.next().value + g.return(5).value + String(g.next().done)`, "47true"},
		{"new", `const m = new api.Made(7); m.v + m.n + String(m instanceof api.Made)`, "49true"},
		{"new spread", `new api.Made(...[8]).n`, "8"},
		{"derived", `new api.Derived(9).n + new api.Derived(1).v`, "51"},
		{"subclass here", `class S extends api.Made { constructor() { super(3); this.w = 1; } } const s = new S(); [s.v, s.n, s.w, s instanceof S, s instanceof api.Made].join()`, "42,3,1,true,true"},
		{"construct via Reflect", `Reflect.construct(api.Made, [5]).n`, "5"},
		{"callback", `let mine = 8; api.callback(() => [] instanceof Array ? mine : -1)`, "50"},
		{"closure", `api.adder(2)()`, "44"},
		{"rest", `api.sum(1, 2, 3)`, "48"},
		{"call apply bind", `const f = api.read; f.call(null) + f.apply(null, []) + f.bind(null)()`, "126"},
		{"tail call", `"use strict"; function t() { return api.read(); } function u() { return t(); } u()`, "42"},
		{"native callback", `[1, 2].map(api.adder(1)).join()`, "43,43"},
		{"tagged and accessor", "const o = Object.defineProperty({}, 'x', { get: api.read }); o.x", "42"},
		{"async", `await api.later()`, "true"},
		{"async generator", `const out = []; for await (const v of api.agen()) out.push(v); out.join()`, "42,43"},
	} {
		if got := runIn(t, c, i, tc.src); got != tc.want {
			t.Errorf("%s: got %s, want %s", tc.name, got, tc.want)
		}
	}
}

// Deep recursion through two realms ends in a catchable RangeError.
func TestCrossRealmRecursionIsCatchable(t *testing.T) {
	p := newModuleSession(t, map[string]string{
		"m": `let depth = 0; export const api: any = { bounce(f: any) { depth++; return f(); } };`,
	})
	apiVal, errs := p.RunCode(`import { api } from "m"; api;`, RunOptions{ModuleName: "/main.ts", Filename: "/main.ts"})
	if len(errs) > 0 {
		t.Fatal(errs)
	}
	c, _ := p.NewContext()
	c.SetGlobal("api", apiVal)
	p.SetIgnoreTypeErrors(true)
	got := runIn(t, c, 0, `function f() { return api.bounce(f); } let r; try { f(); } catch (e) { r = e.name; } r`)
	if got != "RangeError" {
		t.Fatalf("got %s, want RangeError", got)
	}
	if got := runIn(t, c, 1, `1 + 1`); got != "2" {
		t.Fatalf("afterwards: got %s", got)
	}
}

var benchSink vm.Value

// BenchmarkCrossRealmCall is the price of leaving the realm for one call.
func BenchmarkCrossRealmCall(b *testing.B) {
	p := NewPaserati()
	defer p.Cleanup()
	fn, errs := p.RunCode(`let n = 1; (function () { return n; })`, RunOptions{ModuleName: "/main.ts", Filename: "/main.ts"})
	if len(errs) > 0 {
		b.Fatal(errs)
	}
	c, _ := p.NewContext()
	c.SetGlobal("f", fn)
	p.SetIgnoreTypeErrors(true)
	loop, errs := c.RunCode(`(function (n) { let r; for (let i = 0; i < n; i++) r = f(); return r; })`, RunOptions{ModuleName: "/b.ts", Filename: "/b.ts"})
	if len(errs) > 0 {
		b.Fatal(errs)
	}
	b.ResetTimer()
	benchSink, _ = c.Call(loop, vm.Undefined, vm.NumberValue(float64(b.N)))
}

// The errors [[Construct]] raises about what a derived constructor returned
// belong to the caller's realm; one raised inside the constructor does not.
func TestDerivedConstructorErrorsAreTheCallers(t *testing.T) {
	p := NewPaserati()
	defer p.Cleanup()
	p.SetSkipTypeCheck(true)
	other, err := p.NewContext()
	if err != nil {
		t.Fatal(err)
	}
	p.vmInstance.GlobalObject.SetOwn("other", other.Global())
	v, errs := p.RunCode(`
		const make = (body) => other.eval("(class extends Object { constructor() {" + body + "} })");
		const thrown = (C) => { try { new C(); } catch (e) { return e; } };
		const inner = other.eval("(class extends Object { constructor() { super(); try { new (class extends Object { constructor() { return 1; } }); } catch (e) { this.e = e; } } })");
		[thrown(make("return null")) instanceof TypeError, thrown(make("")) instanceof ReferenceError,
			thrown(make("this")) instanceof other.ReferenceError, new inner().e instanceof other.TypeError].join();
	`, RunOptions{})
	if len(errs) > 0 {
		t.Fatal(errs)
	}
	if want := "true,true,true,true"; v.ToString() != want {
		t.Errorf("got %q, want %q", v.ToString(), want)
	}
}
