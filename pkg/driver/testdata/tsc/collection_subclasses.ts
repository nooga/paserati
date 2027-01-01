class A extends Map<string, number> { z() { return this.get("a"); } }
const a: 5 = new A().get("x");
const a2: 5 = new A([["a", 1]]).z();
new A([["a", "b"]]);
class B extends Map { }
const b: 5 = new B().get(1);
class C<T> extends Set<T> { constructor(x: T[]) { super(x); } }
const c: 5 = new C([1]).values().next().value;
class D extends Map<string, number> { constructor() { super([["a", 1]]); } }
class E extends Map<string, number> { constructor() { super([["a", "q"]]); } }
Map(); Set([1]);
const M2 = Map; const m2: 5 = new M2([["a", 1]]);
const M3: typeof Map = Map; new M3<string, number>();
class F extends WeakMap<object, string> {} ; const f: 5 = new F().get({});
class G extends Set<string> { override add(v: string) { return super.add(v.trim()); } }
const g: 5 = new G(["a"]).add("x");
const w: 5 = new WeakRef({ a: 1 }).deref();
new WeakMap([[1, 2]]); new WeakSet([1]);
