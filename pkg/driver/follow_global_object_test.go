package driver

import (
	"testing"

	"github.com/nooga/paserati/pkg/builtins"
	"github.com/nooga/paserati/pkg/vm"
)

// followingRealm is a realm whose global object is an object of the main
// realm, as node:vm contexts are (paserati#801). run evaluates a script in it,
// main one in the main realm, where the object is called sandbox.
type followingRealm struct {
	realm     *vm.Realm
	global    *vm.PlainObject
	run, main func(src string) string
}

func newFollowingRealm(t *testing.T) followingRealm {
	t.Helper()
	p := NewPaserati()
	t.Cleanup(p.Cleanup)
	p.SetIgnoreTypeErrors(true)
	m := p.GetVM()
	r := m.CreateRealm()
	if err := p.InitializeRealmBuiltins(r, builtins.GetStandardInitializers()); err != nil {
		t.Fatal(err)
	}
	run := func(src string) string {
		v, errs := p.RunScript(src, "s.js")
		if len(errs) > 0 {
			return "throws " + errs[0].Error()
		}
		return v.ToString()
	}
	run(`var sandbox = { seen: 1 }`)
	sandbox, _ := m.GetGlobal("sandbox")
	r.FollowGlobalObject(sandbox.AsPlainObject())
	return followingRealm{realm: r, global: sandbox.AsPlainObject(), main: run, run: func(src string) (got string) {
		m.WithRealm(r, func() { got = run(src) })
		return got
	}}
}

func TestRealmFollowsGlobalObject(t *testing.T) {
	type step struct{ where, src, want string }
	const in, out = "in", "out"
	for _, c := range []struct {
		name  string
		steps []step
	}{
		{"property", []step{{in, `seen + "," + globalThis.seen + "," + typeof seen`, "1,1,number"}}},
		{"implicit global changed outside", []step{
			{in, `x = 1`, "1"}, {out, `sandbox.x = 9`, "9"}, {in, `x + "," + globalThis.x`, "9,9"},
			{out, `delete sandbox.x`, "true"}, {in, `typeof x + "," + typeof globalThis.x + "," + ("x" in globalThis)`, "undefined,undefined,false"}}},
		{"assigned as a property", []step{
			{in, `this.x = 1; globalThis.x = 2; x`, "2"}, {out, `sandbox.x = 9`, "9"}, {in, `x`, "9"}, {out, `sandbox.x`, "9"}}},
		{"var", []step{
			{in, `var v = 1; v`, "1"}, {out, `sandbox.v = 9`, "9"}, {in, `var v; v`, "9"},
			{in, `delete v + "," + Object.getOwnPropertyDescriptor(globalThis, "v").configurable`, "false,false"}}},
		{"var over a property", []step{{in, `var seen; seen`, "1"}, {in, `var seen = 2; seen`, "2"}, {out, `sandbox.seen`, "2"}}},
		{"function", []step{
			{in, `function f() { return "in" } f()`, "in"}, {out, `sandbox.f = () => "out"; sandbox.f()`, "out"}, {in, `f()`, "out"}}},
		{"in the middle of a run", []step{
			{out, `sandbox.poke = () => { sandbox.n = 5; delete sandbox.seen }; 0`, "0"},
			{in, `n = 1; var before = n + seen; poke(); before + "," + n + "," + typeof seen`, "2,5,undefined"}}},
		{"function called from outside", []step{
			{in, `count = 0; function inc() { return ++count } 0`, "0"}, {out, `sandbox.count = 10; sandbox.inc()`, "11"},
			{out, `sandbox.count`, "11"}, {in, `count`, "11"}}},
		{"lexical", []step{
			{in, `let lx = 1; const cx = 2; class kx {} lx`, "1"}, {out, `["lx" in sandbox, "cx" in sandbox, "kx" in sandbox].join()`, "false,false,false"},
			{out, `sandbox.lx = 9`, "9"}, {in, `lx = 3; lx + "," + globalThis.lx + "," + cx`, "3,9,2"}, {in, `delete lx`, "false"}}},
		{"accessor", []step{
			{out, `let store = 1; Object.defineProperty(sandbox, "acc", { get() { return store }, set(v) { store = v * 2 }, configurable: true }); 0`, "0"},
			{in, `acc = 5; acc + "," + typeof acc`, "10,number"}, {in, `var acc = 6; acc`, "12"}, {in, `acc++; acc`, "26"}}},
		{"read only", []step{
			{out, `Object.defineProperty(sandbox, "ro", { value: 1 }); 0`, "0"}, {in, `ro = 2; ro`, "1"},
			{in, `(() => { "use strict"; try { ro = 2 } catch (e) { return e.name } })()`, "TypeError"}}},
		{"not extensible", []step{
			{out, `Object.preventExtensions(sandbox); 0`, "0"}, {in, `y = 1; typeof y + "," + ("y" in globalThis)`, "undefined,false"},
			{in, `(() => { "use strict"; try { y = 2 } catch (e) { return e.name } })()`, "ReferenceError"},
			{in, `seen = 4; seen`, "4"}, {in, `let z = 1; z`, "1"}}},
		{"builtins", []step{
			{in, `[typeof Array, typeof globalThis.Array, "Array" in globalThis, [] instanceof Array].join()`, "function,function,true,true"},
			{out, `Object.keys(sandbox).join() + "," + Object.hasOwn(sandbox, "Array")`, "seen,false"},
			{out, `sandbox.Map = 5`, "5"}, {in, `Map + "," + globalThis.Map`, "5,5"},
			{out, `delete sandbox.Map`, "true"}, {in, `typeof Map`, "function"},
			{in, `Set = 1; Set`, "1"}, {out, `sandbox.Set`, "1"},
			{in, `[delete globalThis.WeakMap, typeof WeakMap, delete WeakSet, typeof WeakSet].join()`, "true,undefined,true,undefined"},
			{in, `NaN = 1; undefined = 1; [NaN, undefined, delete NaN].join()`, "NaN,,false"}}},
		{"this", []step{
			{in, `[this === globalThis, (function () { return this })() === globalThis, this.seen].join()`, "true,true,1"},
			{in, `globalThis === sandboxItself()`, "throws"}}},
		{"eval", []step{
			{in, `(0, eval)("var e1 = 1; function e2() {}"); [e1, typeof e2, delete e1, typeof e1].join()`, "1,function,true,undefined"},
			{in, `(function () { return eval("seen") })()`, "1"}, {out, `Object.keys(sandbox).join()`, "seen,e2"}}},
		{"Function", []step{{in, `new Function("g = 7; return g")()`, "7"}, {out, `sandbox.g`, "7"}}},
		{"with", []step{
			{in, `with ({ a: 1 }) { a + seen + typeof Array + typeof nowhere }`, "2functionundefined"},
			{in, `with ({}) { seen = 3; w = 4 } seen + w`, "7"}, {out, `sandbox.seen + sandbox.w`, "7"}}},
		{"unresolvable", []step{{in, `try { nowhere } catch (e) { e.name + e.message }`, "ReferenceErrornowhere is not defined"}}},
		{"loops", []step{{in, `var s = 0; for (var i = 0; i < 100; i++) s += i; s`, "4950"}, {in, `for (k in { q: 1 }); for (var o of [2]); k + o`, "q2"}, {out, `sandbox.i + sandbox.k + sandbox.o`, "100q2"}}},
		{"main realm is not affected", []step{{in, `x = 1; var y2 = 2`, "1"}, {out, `typeof x + typeof y2`, "undefinedundefined"}, {out, `x = 3; globalThis.x`, "3"}, {in, `x`, "1"}}},
	} {
		t.Run(c.name, func(t *testing.T) {
			r := newFollowingRealm(t)
			for _, s := range c.steps {
				run := r.run
				if s.where == out {
					run = r.main
				}
				got := run(s.src)
				if s.want == "throws" && len(got) > 6 && got[:6] == "throws" {
					continue
				}
				if got != s.want {
					t.Errorf("%s %s: got %s, want %s", s.where, s.src, got, s.want)
				}
			}
		})
	}
}

// The host sees and sets the globals of such a realm too, and changes to the
// object made in Go count.
func TestRealmFollowsGlobalObjectFromGo(t *testing.T) {
	r := newFollowingRealm(t)
	r.run("x = 1")
	r.global.SetOwn("x", vm.IntegerValue(9))
	if got := r.run("x + globalThis.x"); got != "18" {
		t.Errorf("after SetOwn: %s", got)
	}
	if v, ok := r.realm.GetGlobal("x"); !ok || v.ToString() != "9" {
		t.Errorf("GetGlobal(x) = %v, %v", v.Inspect(), ok)
	}
	r.global.DeleteOwn("x")
	if got := r.run("typeof x"); got != "undefined" {
		t.Errorf("after DeleteOwn: %s", got)
	}
	if _, ok := r.realm.GetGlobal("x"); ok {
		t.Error("GetGlobal finds a deleted global")
	}
	if v, ok := r.realm.GetGlobal("Array"); !ok || !v.IsCallable() {
		t.Error("GetGlobal does not find a builtin")
	}
	r.realm.SetGlobal("h", vm.IntegerValue(3))
	if got := r.run("h"); got != "3" {
		t.Errorf("after SetGlobal: %s", got)
	}
	if v, _ := r.global.GetOwn("h"); v.ToString() != "3" {
		t.Error("SetGlobal did not set the property")
	}
}
