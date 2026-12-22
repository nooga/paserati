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
