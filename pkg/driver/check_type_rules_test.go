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

// `typeof p` in a signature names the signature's own parameter.
func TestTypeQueryOfParameter(t *testing.T) {
	wantDiagnostics(t, checkJSFiles(t, map[string]string{
		"a.ts": "type F = (x: <T>(p: T) => T) => typeof x;\n" +
			"function g(a: number, b: typeof a): typeof b { return a; }\n" +
			"declare function h(o: { x: string }, ...r: number[]): [typeof o.x, typeof r];\n" +
			"interface I { m(q: number): typeof q; new (r: string): typeof r; (z?: 1): typeof z }\n" +
			"class K { constructor(a: number, b: typeof a) {} m(q: number, r: typeof q): typeof q { return q } }\n" +
			"const o = { m(q: number): typeof q { return q } };\n" +
			"declare let i: I; let ok1: number = i.m(1), ok2: string = new i(\"\"), ok3: 1 | undefined = i();\n" +
			"let bad1: number = h({ x: \"\" })[0];\n" +
			"let bad2: 1 = i();\n" +
			"let bad3: string = o.m(1); new K(1, \"\");\n" +
			"type Bad = (x: number) => typeof y;\n",
	}, "a.ts"), "a.ts:8 TS2322", "a.ts:9 TS2322", "a.ts:10 TS2322", "a.ts:10 TS2345", "a.ts:11 TS2304")
}

// `o?.p` is `o.p` on the non-nullish o, and undefined is added once, only
// when some receiver of the chain can be nullish.
func TestOptionalChainTypes(t *testing.T) {
	wantDiagnostics(t, checkJSFiles(t, map[string]string{
		"a.ts": "interface A { b?: { c: number; f(): string }; g(): { h: number }; s: string }\n" +
			"declare let a: A | undefined, n: A, u: { k: 1 } | { k: \"a\"; z: 1 };\n" +
			"let ok1: string = n?.s, ok2: { h: number } = n?.g(), ok3: number | undefined = a?.s.length, ok4: 1 | \"a\" = u?.k;\n" +
			"let bad1: string = a?.s;\n" +
			"a?.nope;\n" +
			"n?.s.nope;\n" +
			"u?.z;\n" +
			"a?.b.c;\n" +
			"let ok5: number | undefined = a?.b?.c;\n" +
			"let bad2: number = a?.b?.c;\n" +
			"(n?.g)(); (a?.g)!();\n" +
			"(a?.g)();\n",
	}, "a.ts"), "a.ts:4 TS2322", "a.ts:5 TS2339", "a.ts:6 TS2339", "a.ts:7 TS2339", "a.ts:8 TS18048", "a.ts:10 TS2322", "a.ts:12 TS2722")
}

// A test of `x?.kind` narrows x by discriminant, and proves x non-nullish
// when the chain must have run to its end.
func TestOptionalChainNarrowing(t *testing.T) {
	wantDiagnostics(t, checkJSFiles(t, map[string]string{
		"a.ts": "type A = { type: 'A'; name: string }\n" +
			"type B = { type: 'B'; b: number }\n" +
			"function f(arg: A | B | undefined, o: { v?: A | B } | null, k: string, s?: { p: string }) {\n" +
			"  if (arg?.type === 'B') arg.b; else arg?.name;\n" +
			"  if (arg?.type === 'B') { let bad: null = arg; } else { let bad: null = arg; }\n" +
			"  if (o?.v?.type === 'B') o.v.b; else o?.v?.name;\n" +
			"  if (arg?.type === undefined) { let ok: undefined = arg; } else arg.type;\n" +
			"  if (arg?.type) arg.type; else { let ok: undefined = arg; }\n" +
			"  switch (arg?.type) { case 'A': arg.name; break; case 'B': arg.b; break; default: let ok: undefined = arg; }\n" +
			"  if (arg?.['type'] !== 'B') return arg?.name;\n" +
			"  if (typeof s?.p === 'string') s.p;\n" +
			"  if (s?.p === k) s.p; else s.p;\n" +
			"  if (s?.p === 'x') s.p; else { let ok: { p: string } | undefined = s; s.p; }\n" +
			"  if (s?.p !== undefined) s.p;\n" +
			"}\n",
	}, "a.ts"), "a.ts:5 TS2322", "a.ts:5 TS2322", "a.ts:12 TS18048", "a.ts:13 TS18048")
}

// An alias another module keeps to itself is read through where a value of it
// is used: `s.config.root` with `config: Hidden`.
func TestMemberOfUnexportedAliasType(t *testing.T) {
	wantDiagnostics(t, checkJSFiles(t, map[string]string{
		"lib.d.ts": "export interface Server { config: Hidden; next?: Hidden }\n" +
			"interface Base { z: 1; port: number }\n" +
			"type Hidden = Readonly<Omit<Base, 'z'> & { root: string }>;\n" +
			"export declare function serve(): Server;\n",
		"a.ts": "import { serve } from \"./lib\";\n" +
			"const s = serve();\n" +
			"let ok1: string = s.config.root, ok2: number = s.config.port, ok3: string | undefined = s.next?.root;\n" +
			"let bad1: number = s.config.root;\n" +
			"let bad2: number = s.next?.root;\n" +
			"s.config.nope;\n",
	}, "a.ts"), "a.ts:4 TS2322", "a.ts:5 TS2322", "a.ts:6 TS2339")
}
