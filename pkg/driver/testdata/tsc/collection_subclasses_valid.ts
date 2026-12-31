class A extends Map<string, number> { set(k: string, v: number): this { return super.set(k, v); } }
class B extends Map<string, number> { set(k: string, v: number) { super.set(k, v); return this; } }
class C<K, V> extends Map<K, V> { override set(k: K, v: V): this { super.set(k, v); return this; } inc(k: K) { return this.has(k); } }
class D<T> extends Set<T> { add(v: T): this { return super.add(v); } union2(o: Set<T>) { const r = new D<T>(); for (const x of this) r.add(x); for (const x of o) r.add(x); return r; } }
class E extends Set<string> { add(v: string) { return super.add(v.toLowerCase()); } }
class F extends Map<string, number> { set(k: string, v: number) { return super.set(k, v + 1); } get(k: string) { return super.get(k) ?? 0; } }
class G<K, V> extends Map<K, V> { constructor(private f: () => V, it?: Iterable<[K, V]>) { super(it); } get(k: K): V { if (!this.has(k)) this.set(k, this.f()); return super.get(k)!; } delete(k: K) { return super.delete(k); } }
class H extends WeakMap<object, string> { set(k: object, v: string): this { return super.set(k, v); } }
const a: A = new A().set("a", 1); const b: B = new B().set("a", 1).set("b", 2); const d: D<number> = new D<number>().add(1).add(2); const c: C<string, number> = new C<string, number>([["a", 1]]).set("b", 2);
const e: Set<string> = new E(["a"]); const f: Map<string, number> = new F([["a", 1]]); const g = new G<string, number[]>(() => []); g.get("a").push(1); const s = new Set([1]).add(2); s.has(2); const m: Map<string, number> = new Map().set("a", 1);
class P<T> extends Promise<T> { then<A = T, B = never>(f?: ((v: T) => A | PromiseLike<A>) | null, r?: ((e: any) => B | PromiseLike<B>) | null): Promise<A | B> { return super.then(f, r); } }
class Q extends Array<number> { sum() { return this.reduce((a, b) => a + b, 0); } push(...v: number[]) { return super.push(...v); } } const q: number = new Q().sum();
class Er extends Error { constructor(m: string, public code: number) { super(m); this.name = "Er"; } toString() { return super.toString() + this.code; } get st() { return this.stack ?? ""; } } const er: Error = new Er("a", 1); const es: string | undefined = er.stack;
class X extends Map<string, number> { extra() { return 1; } } const x1: number = new X().set("a", 1).set("b", 2).extra(); class Y<T> extends Set<T> { extra() { return 1; } } const y1: number = new Y<string>().add("a").extra(); class Z extends WeakSet<object> { extra() { return 1; } } const z1: number = new Z().add({}).extra();
const mm: Map<string, number> = new Map<string, number>().set("a", 1).set("b", 2); const ss: Set<string> = new Set<string>().add("a"); declare let rm: ReadonlyMap<string, number>; rm = mm; rm = new Map<string, number>().set("a", 1); const fm = (m: Map<string, number>) => m.set("a", 1).get("a"); const u: { set(k: string, v: number): unknown } = mm;
