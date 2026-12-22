package driver

import "testing"

// The expected diagnostics in this file were compared with tsc 6.0.3's.

// Comparison operators and assertions relate their operands by comparability.
func TestComparableRelation(t *testing.T) {
	wantDiagnostics(t, checkJSFiles(t, map[string]string{
		"a.ts": "function f<T, U, V extends T, N extends number, O extends { a: string }>(t: T, u: U, v: V, n: N, o: O) {\n" +
			"  t === v; t === 1; t < v; n === 1; ({}) as T; 1 as N; t as V; t as { a: number };\n" +
			"  t === u;\n" +
			"  t < u;\n" +
			"  t as U;\n" +
			"  n === \"\";\n" +
			"  ({ a: 1 }) as O;\n" +
			"}\n" +
			"declare let guid: string & { $guid: any };\n" +
			"guid === \"\"; \"x\" as typeof guid;\n" +
			"guid === (1 as number);\n" +
			"declare let k: { [x: string]: number };\n" +
			"k as { a: number };\n" +
			"k as { a: string };\n" +
			"declare let c0: new () => { a: 1 };\n" +
			"c0 as new () => { a: 1; b: 2 };\n" +
			"c0 as new () => { b: 2 };\n" +
			"((s: string) => 1) as (s: \"x\") => number;\n" +
			"((s: string) => 1) as (n: number) => 1;\n" +
			"typeof guid === \"symbol\";\n" +
			"typeof guid === \"strin\";\n",
	}, "a.ts"), "a.ts:3 TS2367", "a.ts:4 TS2365", "a.ts:5 TS2352", "a.ts:6 TS2367", "a.ts:7 TS2352",
		"a.ts:11 TS2367", "a.ts:14 TS2352", "a.ts:17 TS2352", "a.ts:19 TS2352", "a.ts:21 TS2367")
}

// An enum member is assignable to the literal type of its value.
func TestEnumMemberToLiteral(t *testing.T) {
	wantDiagnostics(t, checkJSFiles(t, map[string]string{
		"a.ts": "enum E { a = \"a\", b = \"b\" }\n" +
			"enum N { x, y = 5 }\n" +
			"let ok1: \"a\" = E.a, ok2: 5 = N.y; declare let e: E; let ok3: \"a\" | \"b\" = e; e === \"a\";\n" +
			"let bad1: \"b\" = E.a;\n" +
			"let bad2: 0 = N.y;\n" +
			"let bad3: \"a\" = e;\n",
	}, "a.ts"), "a.ts:4 TS2322", "a.ts:5 TS2322", "a.ts:6 TS2322")
}

// The target of an assertion contextually types its operand, and an arrow's
// body is not checked against the target's return type.
func TestAssertionContextuallyTypesOperand(t *testing.T) {
	wantDiagnostics(t, checkJSFiles(t, map[string]string{
		"a.ts": "const f = (v => v.length) as (x: string) => number;\n" +
			"const o = { m: x => x.foo } as { m: (x: { foo: 1 }) => 1 };\n" +
			"const p = [1, \"a\"] as [number, string];\n" +
			"const bad = (v => v.length) as (x: string) => string;\n" +
			"const any1 = (v => 1) as any;\n" +
			"const pair = [1, \"a\"] as [number];\n",
	}, "a.ts"), "a.ts:4 TS2352", "a.ts:5 TS7006", "a.ts:6 TS2352")
}
