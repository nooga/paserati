package driver

import "testing"

// `typeof` never throws, also for a name direct eval cannot resolve (#796),
// and eval code sees its caller's arguments object. What is wanted is what
// Node.js gives.
func TestDirectEvalArguments(t *testing.T) {
	testScripts(t, []scriptsCase{
		{"typeof arguments", []string{`eval("typeof arguments")`}, "undefined"},
		{"typeof unknown", []string{`eval("typeof nope") + eval("typeof (nope)")`}, "undefinedundefined"},
		{"typeof in nested eval", []string{`eval("eval('typeof arguments')")`}, "undefined"},
		{"typeof in arrow in eval", []string{`eval("(() => typeof arguments)()")`}, "undefined"},
		{"typeof in eval in arrow", []string{`(() => eval("typeof arguments"))()`}, "undefined"},
		{"typeof in function in eval", []string{`eval("(function () { return typeof arguments })()")`}, "object"},
		{"bare name", []string{`try { eval("arguments") } catch (e) { String(e) }`}, "ReferenceError: arguments is not defined"},
		{"global of that name", []string{`globalThis.arguments = 5; eval("typeof arguments")`}, "number"},
		{"in function", []string{`function f() { return eval("typeof arguments + arguments.length") } f(1, 2)`}, "object2"},
		{"in strict function", []string{`function f() { "use strict"; return eval("typeof arguments + arguments.length") } f(1, 2)`}, "object2"},
		{"same object", []string{`function f() { return eval("arguments") === arguments } f()`}, "true"},
		{"mapped", []string{`function f(a) { a = 7; return eval("arguments[0]") + eval("arguments[0] = 8, a") + a } f(1)`}, "23"},
		{"in arrow in function", []string{`function f() { return (() => eval("arguments.length"))() } f(1, 2)`}, "2"},
		{"arrow in eval in function", []string{`function f() { return eval("() => arguments.length") } f(1, 2)(9)`}, "2"},
		{"arrow in eval in arrow", []string{`function f() { return (() => eval("(() => arguments[0])()"))() } f(4)`}, "4"},
		{"nested eval in function", []string{`function f() { return eval("eval('arguments.length')") } f(1, 2)`}, "2"},
		{"method", []string{`class D { m() { return eval("arguments.length") } } new D().m(1, 2, 3)`}, "3"},
		{"parameter of that name", []string{`function f(arguments) { return eval("typeof arguments") } f(3)`}, "number"},
		{"local of that name", []string{`function f() { var arguments = 3; return eval("typeof arguments") } f()`}, "number"},
		{"captured local of that name", []string{`function f() { var arguments = 3; return (() => eval("typeof arguments"))() } f()`}, "number"},
		{"var in the eval", []string{`function f() { eval("var arguments = 3"); return eval("typeof arguments") } f()`}, "number"},
		{"not kept for a later script", []string{`function f() { return eval("arguments.length") } f(1)`, `typeof arguments`}, "undefined"},
	})
}
