package driver

import (
	"sort"
	"testing"
)

// wantCheck checks files and compares the diagnostics in any order.
func wantCheck(t *testing.T, files map[string]string, entry string, want ...string) {
	t.Helper()
	sort.Strings(want)
	wantDiagnostics(t, checkJSFiles(t, files, entry), want...)
}

// A private name means the member of the innermost enclosing class body that
// declares it: not that of a same-named class, a shadowing subclass, or
// (for a static one) a derived class.
func TestPrivateNamesResolveLexically(t *testing.T) {
	wantCheck(t, map[string]string{
		"b.ts": "export class Foo { #x = 1; }\n",
		"a.ts": "import { Foo as Other } from './b';\n" +
			"export class Foo {\n" +
			"  #x = 1;\n" +
			"  copy(o: Other) { o.#x; }\n" +
			"}\n" +
			"class Parent {\n" +
			"  #foo = 3;\n" +
			"  static #bar = 5;\n" +
			"  m() {\n" +
			"    const n: number = new Child().#foo;\n" +
			"    Child.#bar;\n" +
			"  }\n" +
			"}\n" +
			"class Child extends Parent { #foo = 'foo'; }\n" +
			"interface I extends Parent {}\n" +
			"declare const i: I;\n" +
			"i.#foo;\n" +
			"class Outer {\n" +
			"  #p = 0;\n" +
			"  static d = new Outer().#p;\n" +
			"  static In = class Inner { m() { new Outer().#p; } };\n" +
			"}\n",
	}, "a.ts", "a.ts:4 TS18013", "a.ts:11 TS2339", "a.ts:17 TS18013")
}

// Private methods are not writable and a set-only private accessor is not
// readable; destructuring into one only writes it.
func TestPrivateMemberWrites(t *testing.T) {
	wantCheck(t, map[string]string{
		"a.ts": "class A {\n" +
			"  #m() {}\n" +
			"  set #v(x: number) {}\n" +
			"  f(o: any) {\n" +
			"    this.#m = () => {};\n" +
			"    o.#m = 1;\n" +
			"    this.#v = 1;\n" +
			"    ({ a: this.#v } = { a: 1 });\n" +
			"    [this.#v] = [1];\n" +
			"    this.#v;\n" +
			"    this.#v += 1;\n" +
			"  }\n" +
			"}\n",
	}, "a.ts", "a.ts:5 TS2803", "a.ts:6 TS2803", "a.ts:10 TS2806", "a.ts:11 TS2806")
}

// Static private names are no part of a class's type for relations.
func TestStaticPrivateNamesAreNotRelated(t *testing.T) {
	wantCheck(t, map[string]string{
		"a.ts": "class A { static #x = 1; static y = A.#x; }\n" +
			"const ok: typeof A = class { static y = 2; };\n" +
			"const bad: typeof A = class {};\n",
	}, "a.ts", "a.ts:3 TS2741")
}

// @type, @readonly, @private and @protected on a JavaScript class member
// stand for the TypeScript syntax.
func TestJSDocOnClassMembers(t *testing.T) {
	wantCheck(t, map[string]string{
		"a.js": "class C {\n" +
			"  /** @type {{ foo?: string } | undefined} */\n" +
			"  #a;\n" +
			"  /** @type {string=} */\n" +
			"  b = undefined;\n" +
			"  /** @type {number} */\n" +
			"  c = 'x';\n" +
			"  /** @readonly */\n" +
			"  d = 1;\n" +
			"  /** @private */\n" +
			"  e = 1;\n" +
			"  /** @protected */\n" +
			"  f() { return this.#a; }\n" +
			"}\n" +
			"const c = new C();\n" +
			"c.d = 2;\n" +
			"c.e;\n" +
			"c.f();\n",
	}, "a.js", "a.js:7 TS2322", "a.js:16 TS2540", "a.js:17 TS2341", "a.js:18 TS2445")
}

// A protected member is reachable from the classes derived from the one that
// declares it, nested classes included, but only through an instance of the
// innermost such class (TS2446).
func TestProtectedAccessThroughInstance(t *testing.T) {
	wantCheck(t, map[string]string{
		"a.ts": "class A { protected x = 1; protected static s = 1; private p = 1; }\n" +
			"class B extends A {\n" +
			"  m(a: A, b: B, c: C) {\n" +
			"    a.x;\n" +
			"    b.x; this.x; A.s;\n" +
			"    c.x;\n" +
			"    class D { f(a: A, b: B) { b.x; a.x; } }\n" +
			"  }\n" +
			"}\n" +
			"class C extends A {}\n" +
			"function ok(this: B) { this.x; }\n" +
			"interface I extends A {}\n" +
			"declare const i: I;\n" +
			"i.x;\n" +
			"i.p;\n",
	}, "a.ts", "a.ts:4 TS2446", "a.ts:6 TS2446", "a.ts:7 TS2446", "a.ts:14 TS2445", "a.ts:15 TS2341")
}

// Destructuring reads members under the same rules, and the member of an
// intersection base is public when any part's is.
func TestAccessibilityInPatternsAndMixins(t *testing.T) {
	wantCheck(t, map[string]string{
		"a.ts": "class K { private p = 1; protected q = 1; m() { const { p, q } = this; } }\n" +
			"const { p } = new K();\n" +
			"function f({ q }: K) {}\n" +
			"class Prot { constructor(...a: any[]) {} protected v = 1; }\n" +
			"class Pub { constructor(...a: any[]) {} public v = 1; }\n" +
			"declare function mix<T, U>(a: T, b: U): T & U;\n" +
			"class M extends mix(Prot, Pub) {}\n" +
			"new M().v;\n",
	}, "a.ts", "a.ts:2 TS2341", "a.ts:3 TS2445")
}

// TestMemberKindOverrides covers a member that overrides one of another kind
// (property, accessor, method), body-less accessors, and `override` against a
// mixin base declared below the class.
func TestMemberKindOverrides(t *testing.T) {
	wantCheck(t, map[string]string{"a.ts": `declare class Animal { get sound(): string; set sound(v: string); get age(): number; static get count(): number; }
const s: number = new Animal().sound;
new Animal().age = 1;
Animal.count = 2;
class Lion extends Animal { sound = 'RAWR!' }
abstract class P { abstract get p(): string; abstract open: string; q = 1; get r(): any { return 1; } m(): any {} }
const t: number = (null as any as P).p;
abstract class Q extends P { get open() { return ''; } q(): any { return 1; } r() { return 1; } get m() { return 1; } p = ''; }
abstract class A1 { get z() { return 1; } }
abstract class A2 extends A1 { abstract z: number; }
class G<T> { 'str' = 1; g?: T; }
class H extends G<string> { get 'str'() { return 1; } get g() { return ''; } }
class Mixed extends mix(GA, GB) { override get v() { return true; } override get w() { return true; } }
declare function mix<T extends object, U extends object>(t: T, u: U): T & U;
declare class GA { constructor(...args: any[]); get v(): boolean; }
declare class GB { constructor(...args: any[]); get v(): boolean; }
class Pair { get a() { return ''; } }
class Two extends (null as any as new () => Pair & { b: number }) { a = ''; }
`}, "a.ts",
		"a.ts:2 TS2322", "a.ts:3 TS2540", "a.ts:4 TS2540", "a.ts:5 TS2610", "a.ts:7 TS2322",
		"a.ts:8 TS2416", "a.ts:8 TS2425", "a.ts:8 TS2426", "a.ts:8 TS2416", "a.ts:8 TS2423",
		"a.ts:10 TS2610", "a.ts:12 TS2611", "a.ts:12 TS2611", "a.ts:13 TS4113", "a.ts:18 TS2610")
}

// A `declare class` exists from the start: using it above its declaration is
// no error, and its members are inherited.
func TestAmbientClassUsedAboveDeclaration(t *testing.T) {
	wantCheck(t, map[string]string{
		"a.ts": "class X extends D { m2() { return this.v; } }\n" +
			"D.name;\n" +
			"const a: string = new X().m2();\n" +
			"declare class D { v: number; }\n",
	}, "a.ts", "a.ts:3 TS2322")
}

// `super` in a computed member name is its own error (TS2466), unless the
// name sits where a super call is legal or in a function of its own.
func TestSuperInComputedName(t *testing.T) {
	wantCheck(t, map[string]string{"a.ts": `class Base { foo() { return "x"; } }
class A extends Base { [(super(), "prop")]() { } }
class B extends Base {
  constructor() {
    super();
    const f = () => { const o = { [(super(), "prop")]() { } }; };
    const g = () => { super(); };
  }
}
`}, "a.ts", "a.ts:2 TS2466", "a.ts:6 TS2466", "a.ts:7 TS2337")
}

// TestObjectLiteralNames covers tsc's rules for members sharing a name: two
// properties, two methods, the same accessor twice, and accessors mixed with
// other members, which end the check of that literal.
func TestObjectLiteralNames(t *testing.T) {
	wantCheck(t, map[string]string{"a.ts": `const a = { p: 1, "p": 2 };
const b = { m() {}, m() {} };
const c = { get x() { return 1; }, get x() { return 1; } };
const d = { get x() { return 1; }, set x(v) { } };
const e = { x: 1, get x() { return 1; }, x: 2, x: 3 };
const f = { get x() { return 1; }, x: 1 };
const g = { get [1 + 1]() { return 1; }, get [1 + 1]() { return 1; } };
const h: { [k: string]: number } = { get x() { return 1; }, get x() { return 1; } };
const i = { 1: 1, 0x1: 2 };
const j: object = { m() {}, m: 1 };
`}, "a.ts",
		"a.ts:1 TS1117", "a.ts:2 TS2300", "a.ts:3 TS2300", "a.ts:3 TS2300", "a.ts:3 TS1118",
		"a.ts:5 TS2300", "a.ts:5 TS2300", "a.ts:5 TS1119", "a.ts:6 TS1119",
		"a.ts:8 TS2300", "a.ts:8 TS2300", "a.ts:8 TS1118", "a.ts:9 TS1117", "a.ts:10 TS1119")
}

// A let or const read before its declaration (TS2448) is also unassigned there
// (TS2454), unless its type admits undefined, it was assigned first, or the
// code never runs. A function called on the spot does not defer its uses.
func TestUseBeforeDeclarationIsUnassigned(t *testing.T) {
	wantCheck(t, map[string]string{"a.ts": `l1; let l1 = 1;
function f() { c2; const c2 = {}; const u = () => c3; c3; const c3 = 1; }
{ c4; const c4 = 1; }
for (const q of q) {}
const [d1 = d2, d2] = [1, 2];
c7; const c7: any = 1; c8; const c8: number | undefined = 1;
typeof c9; const c9 = 1;
namespace N { n1; const n1 = 1; }
let s1: number = s1;
a1 = 2; a1; let a1 = 1;
(() => { i1; })(); let i1 = 1;
x1!; let x1 = 1;
function g() { return; r1; const r1 = 1; }
(() => { j1; })(); let j1 = 1;
(function () { i2; })(); let i2 = 1;
function g2() { return; q1; const q1 = 1; }
function h() { return; let r2: number; r2; }
function k() { throw 1; r3; let r3 = 1; }
(async () => { i4; })(); let i4 = 1;
export {};
`}, "a.ts",
		"a.ts:1 TS2448",
		"a.ts:1 TS2454",
		"a.ts:2 TS2448",
		"a.ts:2 TS2448",
		"a.ts:2 TS2454",
		"a.ts:2 TS2454",
		"a.ts:3 TS2448",
		"a.ts:3 TS2454",
		"a.ts:4 TS2448",
		"a.ts:4 TS7022",
		"a.ts:5 TS2448",
		"a.ts:6 TS2448",
		"a.ts:6 TS2448",
		"a.ts:7 TS2448",
		"a.ts:7 TS2454",
		"a.ts:8 TS2448",
		"a.ts:8 TS2454",
		"a.ts:9 TS2448",
		"a.ts:9 TS2454",
		"a.ts:10 TS2448",
		"a.ts:10 TS2448",
		"a.ts:11 TS2448",
		"a.ts:11 TS2454",
		"a.ts:12 TS2448",
		"a.ts:13 TS2448",
		"a.ts:14 TS2448",
		"a.ts:14 TS2454",
		"a.ts:15 TS2448",
		"a.ts:15 TS2454",
		"a.ts:16 TS2448",
		"a.ts:18 TS2448",
		"a.ts:19 TS2448",
		"a.ts:19 TS2454")
}

// A function type with type parameters is a type of its own, not a generic
// awaiting arguments. A function it types contextually takes its parameters
// and return type in terms of those type parameters; an optional parameter
// includes undefined.
func TestGenericContextualSignature(t *testing.T) {
	wantCheck(t, map[string]string{"a.ts": `type Id = <T>(x: T) => T;
let id: Id = (x) => x;
let n: number = id(1);
type MaybeId = <T>(t: T) => T | void;
const m1: MaybeId = (t) => {};
const m2: MaybeId = (t) => t;
const m3: Id = (t) => 1;
type Bounded = <T extends { a: number }>(t: T) => T;
const b1: Bounded = function (t) { return t; };
function make(): Bounded { return function (t) { return t; }; }
type Opt = <D extends Date>(d: D, o?: { a?: number }) => string;
type Opt2 = (d: Date, o?: string) => string;
const o1: Opt = (d, o) => "x";
const o2: Opt = (d, o) => { const z: object = o; return "x"; };
const o3: Opt2 = (d, o) => { const z: string = o; return "x"; };
const o4: Opt2 = (d, o = "y") => { const z: string = o; return "x"; };
declare function takes<T extends <U>(x: U) => void>(x: T): T;
takes(1);
takes((x) => {});
declare const xs: number[];
xs.filter((p, i, all) => all.indexOf(p) === i).map((p, i) => i + p);
export {};
`}, "a.ts",
		"a.ts:7 TS2322",
		"a.ts:14 TS2322",
		"a.ts:15 TS2322",
		"a.ts:18 TS2345")
}

// ClassDecorator and the other legacy decorator types are function types.
func TestLegacyDecoratorTypes(t *testing.T) {
	wantCheck(t, map[string]string{"a.ts": `const c1: ClassDecorator = (t) => {};
const c2: ClassDecorator = (t) => t;
const c3: ClassDecorator = 1;
function Injectable(): ClassDecorator { return (target) => {}; }
@Injectable() class A {}
declare const p: PropertyDecorator;
declare const m: MethodDecorator;
declare const q: ParameterDecorator;
class B { x = p; f = m; g = q; }
export {};
`}, "a.ts",
		"a.ts:3 TS2322")
}

// A class static block is checked like a static method body that runs where
// the class is defined.
func TestClassStaticBlockBodies(t *testing.T) {
	wantCheck(t, map[string]string{"a.ts": `class Base { static b = 1; protected static pb = 2; i = 3; static m(): string { return ""; } }
class A extends Base {
  static #p = 1;
  static s: string;
  static {
    const q: number = "x";
    missing;
    this.s = 1;
    this.#p = "a";
    this.nope;
    super.m().length;
    super.nope;
    this.pb;
    A.s = "a";
    let x = 1; x = "a";
    const f = () => this.b;
    f().length;
  }
  static { x; var v = 1; }
  static { v; }
}
class G<T> { static g: T[]; static n = 1; static { this.n = "a"; let t: T; } }
const E = class { static z = 1; static { this.z = "b"; later; } };
const later = 1;
let set: number;
class S { static { set = 1; } }
set;
let friend: (a: Priv) => number;
class Priv { #v = 1; static { friend = (a) => a.#v; } }
friend(new Priv()).toFixed();
function inner() { class I { static { const u: string = 1; after; } } const after = 1; return I; }
class N { static { class M { static { const k: string = 2; } } } }
export {};
function outer() {
  class I { static { fn(); vv; new J2(); const g = () => late; } static x: J2; }
  function fn() {}
  var vv = 1;
  const late = 1;
  class J2 {}
  return I;
}
`}, "a.ts",
		"a.ts:6 TS2322",
		"a.ts:7 TS2304",
		"a.ts:8 TS2322",
		"a.ts:9 TS2322",
		"a.ts:10 TS2339",
		"a.ts:12 TS2339",
		"a.ts:15 TS2322",
		"a.ts:17 TS2339",
		"a.ts:19 TS2304",
		"a.ts:20 TS2304",
		"a.ts:22 TS2302",
		"a.ts:22 TS2302",
		"a.ts:22 TS2322",
		"a.ts:23 TS2322",
		"a.ts:23 TS2448",
		"a.ts:23 TS2454",
		"a.ts:31 TS2322",
		"a.ts:31 TS2448",
		"a.ts:31 TS2454",
		"a.ts:32 TS2322",
		"a.ts:35 TS2449",
		"a.ts:35 TS2454")
}
