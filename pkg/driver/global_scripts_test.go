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
				msg = msg[i+len("Uncaught "):]
			}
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
