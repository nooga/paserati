package driver

import "testing"

// Names in a with block that its object does not have are looked up like any
// other global (#797), and typeof sees those it has (#806). Node gives the
// same results.
func TestWithNameLookup(t *testing.T) {
	const setup = `
Object.defineProperty(globalThis, "acc", { get() { return 42; }, configurable: true });
Object.defineProperty(globalThis, "bad", { get() { throw new TypeError("t"); }, configurable: true });
Object.setPrototypeOf(globalThis, { inherited: 5, __proto__: Object.getPrototypeOf(globalThis) });
let lexical = "script";
function run(body, o) {
  try { return String(new Function("o", body)(o)); } catch (e) { return e instanceof ReferenceError ? "ReferenceError" : String(e); }
}`
	var cases []scriptsCase
	for _, c := range []struct{ src, want string }{
		{`run("with (o) { return typeof c }", { c: 1 })`, "number"},
		{`run("with (o) { return typeof nowhere }", {})`, "undefined"},
		{`run("with (o) { return typeof acc }", {})`, "number"},
		{`run("with (o) { return acc }", {})`, "42"},
		{`run("with (o) { return acc }", { acc: "own" })`, "own"},
		{`run("with (o) { acc += 1; return acc }", {})`, "42"},
		{`run("with (o) { return (() => typeof c)() }", { c: 1 })`, "number"},
		{`run("with (o) { return (() => acc)() }", {})`, "42"},
		{`run("with (o) { return bad }", {})`, "TypeError: t"},
		{`run("with (o) { return typeof bad }", {})`, "TypeError: t"},
		{`run("with (o) { bad += 1 }", {})`, "TypeError: t"},
		{`run("with (o) { try { return bad } catch (e) { return 'caught ' + e.message } }", {})`, "caught t"},
		{`run("with (o) { return nowhere }", {})`, "ReferenceError"},
		{`run("with (o) { nowhere += 1 }", {})`, "ReferenceError"},
		{`run("with (o) { return inherited }", {})`, "5"},
		{`run("with (o) { return lexical + typeof lexical }", {})`, "scriptstring"},
		{`run("with (o) { typeof late; let late = 1; }", {})`, "ReferenceError"},
		{`run("with (o) { const r = late; let late = 1; }", {})`, "ReferenceError"},
		{`run("{ with (o) { late } let late = 1; }", {})`, "ReferenceError"},
		{`run("let c = 's'; with (o) { return typeof c }", { c: 1 })`, "number"},
		{`run("let c = 's'; with (o) { return typeof c }", {})`, "string"},
		{`run("with (o) { return typeof hasOwnProperty }", Object.create(null))`, "function"},
		{`run("with (o) { return typeof c }", { c: 1, [Symbol.unscopables]: { c: true } })`, "undefined"},
		{`run("with (o) { return typeof c }", new Proxy({}, { has: (t, k) => k === "c", get: (t, k) => k === "c" ? 1n : undefined }))`, "bigint"},
	} {
		cases = append(cases, scriptsCase{c.src, []string{setup, c.src}, c.want})
	}
	testScripts(t, cases)
}
