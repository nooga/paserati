package driver

import (
	"strings"
	"testing"

	"github.com/nooga/paserati/pkg/vm"
)

// runScripts runs each source as a separate Script of one session and returns
// what the last one evaluates to, or "throws <error>" for the first that
// fails.
func runScripts(t *testing.T, sources []string) string {
	t.Helper()
	p := NewPaserati()
	t.Cleanup(p.Cleanup)
	p.SetIgnoreTypeErrors(true)
	v := vm.Undefined
	for _, src := range sources {
		var errs []error
		value, runErrs := p.RunScript(src, "script.js")
		for _, e := range runErrs {
			errs = append(errs, e)
		}
		if len(errs) > 0 {
			msg := errs[0].Error()
			if i := strings.Index(msg, "Uncaught "); i >= 0 {
				msg = strings.TrimPrefix(msg[i+len("Uncaught "):], "exception: ")
			}
			msg, _, _ = strings.Cut(msg, "\n")
			return "throws " + msg
		}
		v = value
	}
	return v.ToString()
}

type scriptsCase struct {
	name    string
	scripts []string
	want    string
}

func testScripts(t *testing.T, cases []scriptsCase) {
	t.Helper()
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			if got := runScripts(t, c.scripts); got != c.want {
				t.Errorf("got %s, want %s", got, c.want)
			}
		})
	}
}

// CreateGlobalVarBinding and CreateGlobalFunctionBinding for a name that
// exists already (#794). What is wanted is what vm.runInThisContext gives in
// Node.
func TestScriptVarKeepsExistingGlobal(t *testing.T) {
	const attrs = `var d = Object.getOwnPropertyDescriptor(globalThis, "y"); [d.value, d.writable, d.enumerable, d.configurable].join()`
	testScripts(t, []scriptsCase{
		{"var", []string{`var y = 6`, `var y;`, `y`}, "6"},
		{"var by for", []string{`var y = 6`, `for (var y; false;) {}`, `y`}, "6"},
		{"property", []string{`globalThis.y = 6`, `var y;`, `y + "," + globalThis.y`}, "6,6"},
		{"property set in the same script", []string{`globalThis.y = 6; 0`, `var before = y; var y; before`}, "6"},
		{"implicit global", []string{`y = 6`, `var y;`, `y`}, "6"},
		{"implicit global stays deletable", []string{`y = 6`, `var y;`, `delete globalThis.y + "," + typeof y`}, "true,undefined"},
		{"property stays deletable", []string{`globalThis.y = 6`, `var y;`, attrs}, "6,true,true,true"},
		{"new var is not deletable", []string{`var y;`, `delete globalThis.y + "," + ("y" in globalThis)`}, "false,true"},
		{"var twice is not deletable", []string{`var y = 1;`, `var y;`, attrs}, "1,true,true,false"},
		{"function", []string{`function y() { return 7 }`, `var y;`, `y()`}, "7"},
		{"function over var", []string{`var y = 1`, `function y() { return 7 }`, `y() + "," + globalThis.y()`}, "7,7"},
		{"function redefines a property", []string{`Object.defineProperty(globalThis, "y", { value: 1, configurable: true })`,
			`function y() { return 7 }`, `var d = Object.getOwnPropertyDescriptor(globalThis, "y"); [d.value(), d.writable, d.enumerable, d.configurable].join()`}, "7,true,true,false"},
		{"accessor", []string{`Object.defineProperty(globalThis, "y", { get() { return 8 }, configurable: true })`, `var y;`, `y`}, "8"},
		{"builtin", []string{`var Array;`, `typeof Array`}, "function"},
		{"undefined", []string{`var undefined = 42;`, `typeof undefined`}, "undefined"},
		{"value by a later script", []string{`var y = 6`, `var y = 7;`, `y + globalThis.y`}, "14"},
		{"same script again", []string{`var y = (globalThis.y || 0) + 1;`, `var y = (globalThis.y || 0) + 1;`, `y`}, "2"},
	})
}

// Top-level let, const and class belong to the global environment's
// declarative record: they are not properties of the global object, and a
// property of the same name is another variable (#795). What is wanted is what
// vm.runInThisContext gives in Node.
func TestScriptLexicalIsNotAGlobalProperty(t *testing.T) {
	const all = `let lx = 1; const cx = 2; class kx {}`
	testScripts(t, []scriptsCase{
		{"in", []string{all, `["lx" in globalThis, "cx" in globalThis, "kx" in globalThis].join()`}, "false,false,false"},
		{"get", []string{all, `[globalThis.lx, globalThis["cx"], globalThis.kx, Object.hasOwn(globalThis, "lx")].join()`}, ",,,false"},
		{"set makes a property", []string{all, `globalThis.lx = 9`, `[lx, globalThis.lx, globalThis["lx"], "lx" in globalThis].join()`}, "1,9,9,true"},
		{"computed set", []string{all, `globalThis["lx"] = 9`, `[lx, globalThis.lx, globalThis["lx"]].join()`}, "1,9,9"},
		{"set twice", []string{all, `globalThis.lx = 9; globalThis.lx = 10; [lx, globalThis.lx].join()`}, "1,10"},
		{"assignment leaves the property", []string{all, `globalThis.lx = 9; lx = 3; [lx, globalThis.lx].join()`}, "3,9"},
		{"defineProperty", []string{all, `Object.defineProperty(globalThis, "lx", { value: 9, configurable: true }); lx = 4; [lx, globalThis.lx].join()`}, "4,9"},
		{"accessor", []string{all, `Object.defineProperty(globalThis, "lx", { get() { return 9 }, configurable: true }); [lx, globalThis.lx].join()`}, "1,9"},
		{"Reflect.set", []string{all, `Reflect.set(globalThis, "lx", 9); [lx, globalThis.lx].join()`}, "1,9"},
		{"delete the property", []string{all, `globalThis.lx = 9; [delete globalThis.lx, lx, globalThis.lx, "lx" in globalThis].join()`}, "true,1,,false"},
		{"delete no property", []string{all, `[delete globalThis.lx, Reflect.deleteProperty(globalThis, "cx"), lx, cx].join()`}, "true,true,1,2"},
		{"delete the binding", []string{all, `[delete lx, lx].join()`}, "false,1"},
		{"let over a property", []string{`globalThis.y = 5`, `let y = 1`, `[y, globalThis.y, delete globalThis.y, y].join()`}, "1,5,true,1"},
		{"let over an implicit global", []string{`y = 5; y = 6`, `let y = 1; y = 2`, `[y, globalThis.y].join()`}, "2,6"},
		{"let over an accessor", []string{`Object.defineProperty(globalThis, "y", { get() { return 5 }, configurable: true })`, `let y = 1`, `[y, globalThis.y].join()`}, "1,5"},
		{"class over a builtin", []string{`const E = Event; class Event {}`, `0`}, "throws ReferenceError: Cannot access 'Event' before initialization"},
		{"let over a builtin", []string{`globalThis.M = Map`, `let Map = 1`, `[Map, globalThis.Map === M].join()`}, "1,true"},
		{"function sees the binding", []string{all, `function f() { return lx } globalThis.lx = 9; f()`}, "1"},
		{"eval", []string{all, `globalThis.lx = 9; [eval("lx"), (0, eval)("lx"), (0, eval)("typeof kx")].join()`}, "1,1,function"},
		{"eval var clash", []string{all, `(0, eval)("var lx = 2")`}, "throws SyntaxError: Identifier 'lx' has already been declared"},
		{"typeof", []string{all, `globalThis.lx = "s"; typeof lx`}, "number"},
		{"with", []string{all, `globalThis.lx = 9; with ({}) { lx + "," + typeof lx }`}, "1,number"},
		{"with sets", []string{all, `globalThis.lx = 9; with ({}) { lx = 2 } [lx, globalThis.lx].join()`}, "2,9"},
		{"dead zone", []string{`globalThis.y = 5; 0`, `let r; try { y } catch (e) { r = e.name } let y = 1; [r, y, globalThis.y].join()`}, "ReferenceError,1,5"},
		{"var is a property", []string{`var v = 1`, `globalThis.v = 9; [v, globalThis.v, "v" in globalThis].join()`}, "9,9,true"},
		{"not extensible, implicit", []string{`Object.preventExtensions(globalThis); y = 1; [typeof y, "y" in globalThis].join()`}, "undefined,false"},
		{"not extensible, lexical", []string{`Object.preventExtensions(globalThis); 0`, `let y = 1; y`}, "1"},
	})
}
