// Classes that extend Map, Set, Promise and their like with type arguments.
export {};
class S<T> extends Array<T> { last() { return this[this.length - 1]; } } const s = new S<number>(); s.push(1); s.last(); for (const x of s) x; s.map(x => x); s[0];
class P2 extends Array { } const p = new P2(); p.push(1); p.length;
class LRU<K, V> extends Map<K, V> { constructor(private max: number) { super(); } set(k: K, v: V) { super.set(k, v); if (this.size > this.max) this.delete(this.keys().next().value!); return this; } } const l = new LRU<string, number>(3); l.set("a", 1).get("a")?.toFixed(); l.set(1, 1); const mm: Map<string, number> = l; const mb: Map<string, string> = l; for (const [k, v] of l) { k.trim(); v.nope; } LRU.groupBy;
class DefaultMap<K, V> extends Map<K, V> { constructor(private f: () => V, e?: Iterable<readonly [K, V]>) { super(e); } get(k: K): V { if (!this.has(k)) this.set(k, this.f()); return super.get(k)!; } } new DefaultMap<string, number[]>(() => []).get("a").push(1);
class TS extends Set<string> { add(v: string) { return super.add(v.trim()); } union2(o: Set<string>) { for (const x of o) this.add(x); return this; } } new TS(["a"]).has("a"); const st: Set<string> = new TS(); new TS().forEach(v => v.nope);
class CP<T> extends Promise<T> { x = 1; static make<T>(v: T) { return new CP<T>(r => r(v)); } } async function f() { const v = await new CP<number>(r => r(1)); v.nope; CP.resolve(1); } new CP<number>(r => r("a"));
class WM extends WeakMap<object, string> {} new WM().get({})?.nope; class WS extends WeakSet<object> {} new WS().add({}); class WR extends WeakRef<Date> {} new WR(new Date()).deref()?.nope;
