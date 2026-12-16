package tests

import (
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
