package driver

import (
	"sort"
	"strings"
	"testing"
)

// wantDiagnostics compares the sorted diagnostics got with want, in any order.
func wantDiagnostics(t *testing.T, got []string, want ...string) {
	t.Helper()
	sort.Strings(want)
	if strings.Join(got, ",") != strings.Join(want, ",") {
		t.Fatalf("diagnostics = %v, want %v", got, want)
	}
}

// A JavaScript function without JSDoc types may be called with fewer
// arguments than it has parameters; one with @param tags may not.
func TestJSUntypedParametersAreOptional(t *testing.T) {
	wantDiagnostics(t, checkJSFiles(t, map[string]string{
		"a.js": "function f(x, y) { return x; }\n" +
			"f();\n" +
			"/** @param {number} x */\n" +
			"function g(x) { return x; }\n" +
			"g();\n",
	}, "a.js"), "a.js:1 TS7006", "a.js:1 TS7006", "a.js:5 TS2554")
}

// An interface in a module augmentation merges into the instances of the
// exported class of that name, and one in `declare global` into the type of
// the built-in constructor lib.d.ts gives that name.
func TestAugmentationMergesIntoClass(t *testing.T) {
	wantDiagnostics(t, checkJSFiles(t, map[string]string{
		"vec.ts": "export class Vec { x = 1; }\nexport class Box<T> { v?: T; }\n",
		"aug.ts": "import './vec';\n" +
			"declare module './vec' {\n" +
			"  interface Vec { reverse(): number; }\n" +
			"  interface Box<T> { get(): T; }\n" +
			"}\n" +
			"declare global { interface SymbolConstructor { obs: string; } }\n",
		"use.ts": "import './aug';\n" +
			"import { Vec, Box } from './vec';\n" +
			"const n: number = new Vec().reverse();\n" +
			"const s: string = new Box<string>().get();\n" +
			"const o: number = Symbol.obs;\n" +
			"new Vec().nope;\n",
	}, "use.ts"), "use.ts:5 TS2322", "use.ts:6 TS2339")
}

// Indexing a type without an applicable index signature by a string or
// number is implicitly any.
func TestUnindexableKeyIsImplicitlyAny(t *testing.T) {
	wantDiagnostics(t, checkJSFiles(t, map[string]string{
		"a.ts": "const o = { a: 1 };\n" +
			"for (var k in o) o[k];\n" +
			"declare const anyObject: object;\n" +
			"anyObject[k];\n" +
			"o[5];\n" +
			"const d: { [key: string]: number } = {};\n" +
			"d[k]; d[5];\n" +
			"function f<T extends object>(t: T, m: { [P in keyof T]: 1 }) {\n" +
			"  for (const p in t) { t[p]; m[p]; }\n" +
			"}\n" +
			"const c = { [k]: 1 };\n" +
			"c[k];\n",
	}, "a.ts"), "a.ts:2 TS7053", "a.ts:4 TS7053", "a.ts:5 TS7053")
}
