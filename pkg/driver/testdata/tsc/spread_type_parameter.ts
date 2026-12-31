// An object literal that spreads a type parameter, a rest taken from one, and state updates.
namespace N1 {
  function clone<T extends object>(o: T): T { const r = { ...o }; return r; }
  function withId<T extends object>(o: T): T & { id: number } { return { ...o, id: 1 }; }
  function before<T extends object>(o: T) { return { id: 1, ...o }; }
  before({ a: "x" }).a.trim(); before({ id: "s" }).id;
  function two<T extends object, U>(a: T, b: U): T & U { return { ...a, ...b }; }
  function unc<T>(a: T): T { return { ...a }; }
  function defaults<T extends { a?: number }>(o: T) { return { a: 1, ...o, b: 2 }; }
  defaults({ a: 3, c: "x" }).c.trim(); defaults({ c: "x" }).b.toFixed();
  interface State { n: number; s: string }
  function patch<S extends State>(s: S, p: Partial<S>): S { return { ...s, ...p }; }
  function patch2<S extends State>(s: S): S { return { ...s, n: s.n + 1 }; }
  class Store<S extends object> { constructor(private state: S) {} set(p: Partial<S>) { this.state = { ...this.state, ...p }; } get(): S { return { ...this.state }; } }
  new Store({ a: 1 }).set({ a: 2 });
  function rest1<T extends { id: string }>(o: T) { const { id, ...r } = o; const x: Omit<T, "id"> = r; return x; }
  rest1({ id: "a", z: 1 }).z.toFixed();
  function rest2<T extends { id: string; x: number }>({ id, x, ...r }: T) { return { id, x, r }; }
  rest2({ id: "a", x: 1, w: true }).r.w;
  const rest3 = <P extends object>(p: P & { className?: string }) => { const { className, ...others } = p; return others; };
  rest3({ className: "a", href: "b" }).href.trim();
  function opt<T extends object>(o?: T) { return { ...o, k: 1 }; }
  opt({ a: 1 }).k.toFixed();
  function cnd<T extends object>(o: T, b: boolean) { return { ...o, ...(b ? { extra: 1 } : {}) }; }
  cnd({ a: "s" }, true).a.trim(); cnd({ a: "s" }, true).extra?.toFixed();
  function kv<K extends string, V>(k: K, v: V, o: Record<K, V>): Record<K, V> { return { ...o, [k]: v }; }
  function mapv<T extends Record<string, unknown>>(o: T) { const out: Partial<T> = { ...o }; return out; }
  const { a: _a, ...plain } = { a: 1, b: 2 }; plain.b.toFixed();
  function nested<T extends { m: { q: number } }>(o: T) { const { m: { q }, ...r } = o; return { q, ...r }; }
  nested({ m: { q: 1 }, y: "s" }).y.trim();
  function sp2<T extends object>(o: T) { const r = { ...o, a: 1, b: 2 }; r.a.toFixed(); r.b.toFixed(); return r; }
  function key<T extends object>(o: T, k: keyof T) { const r = { ...o }; return r[k]; }
  function readonly_<T extends object>(o: Readonly<T>): Readonly<T> { return { ...o }; }
  function inUnion<T extends { k: "a" } | { k: "b"; v: number }>(o: T) { return { ...o }; }
  inUnion({ k: "b", v: 1 }).v.toFixed();
  let { ...all } = { z: 1 }; all.z.toFixed();
  function arr<T extends { id: string }>(xs: T[], id: string, p: Partial<T>): T[] { return xs.map(x => (x.id === id ? { ...x, ...p } : x)); }
  function acc<T extends object>(xs: T[]): T { return xs.reduce((a, b) => ({ ...a, ...b }), {} as T); }
  async function res<T extends object>(p: Promise<T>) { return { ...(await p), ok: true as const }; }
  res(Promise.resolve({ a: 1 })).then(r => r.a.toFixed() + r.ok);
}
namespace N2 {
  type EM = { click: { x: number }; key: { code: string } };
  type Ev<K extends keyof EM> = { [P in K]: { readonly name: P; readonly once?: boolean; readonly callback: (ev: EM[P]) => void } }[K];
  function mk<K extends keyof EM>({ name, once = false, callback }: Ev<K>): Ev<K> { return { name, once, callback }; }
  function mk2<K extends keyof EM>(e: Ev<K>): Ev<K> { return e; }
  const e1 = mk({ name: "click", callback: ev => ev.x.toFixed() });
  const e2 = mk2({ name: "key", callback: ev => ev.code.trim() });
  function run<K extends keyof EM>(evs: Ev<K>[]) { for (const e of evs) { e.name; e.callback; } }
  run([{ name: "click", callback: ev => ev.x }, { name: "key", callback: ev => ev.code }]);
}
namespace N3 {
  interface RP<V> { value?: V; multi?: boolean; id?: string; cb?(v: V | undefined): void }
  type Ex<T> = T extends RP<infer U> ? U : never;
  interface P<T> { value?: T; cb?(v: T | undefined): void }
  type Om<T, K extends keyof any> = T extends any ? Pick<T, Exclude<keyof T, K>> : never;
  type Ov<T, U> = Om<T, keyof T & keyof U> & U;
  type SP<W extends RP<any>> = Ov<Om<W, "multi">, P<Ex<W>>>;
  type C = { children?: string | number | {} | null };
  function f<W extends RP<any>>(props: SP<W> & { children?: string }) {
    const o = { ...props, multi: false as const, value: props.value, cb: (v: any) => {} };
    const a: C = o;
    const b: Readonly<C> = o;
    const c: Readonly<C> & Readonly<RP<Ex<W>>> = o;
    const d: Readonly<C> & Readonly<C> & Readonly<RP<Ex<W>>> = o;
    const e: Readonly<RP<Ex<W>>> = o;
  }
  function g<W extends RP<any>>(props: Omit<W, "multi"> & { children?: string }) {
    const o = { ...props, multi: false as const };
    const a: C = o;
    const e: Readonly<RP<Ex<W>>> = o;
  }
}
namespace N4 {
  type Opt<T> = { v?: T; label?: string };
  type H<T, O = Opt<T> | Opt<T>[]> = (n: O | null) => void;
  interface RP<V> { value?: Opt<V> | V; multi?: boolean; id?: string; cb?: H<V> }
  type Ex<T> = T extends RP<infer U> ? U : never;
  interface P<T> { value?: Opt<T> | T; cb?(v: Opt<T> | undefined): void }
  type Om<T, K extends keyof any> = T extends any ? Pick<T, Exclude<keyof T, K>> : never;
  type Ov<T, U> = Om<T, keyof T & keyof U> & U;
  type SP<W extends RP<any>> = Ov<Om<W, "multi">, P<Ex<W>>>;
  type C = { children?: string | number | {} | null };
  interface K { key?: string }
  interface R<T> { ref?: string | ((i: T) => any) }
  type A1<V> = Readonly<C> & Readonly<RP<V>> & K; type A2<V> = Readonly<C> & Readonly<RP<V>> & R<V>; type A3<V> = Readonly<RP<V>> & K; type A4<V> = Readonly<RP<V>>; type A5<V> = Readonly<C> & Readonly<RP<V>>;
  declare function k1<V>(p: A1<V>): void; declare function k2<V>(p: A2<V>): void; declare function k3<V>(p: A3<V>): void; declare function k4<V>(p: A4<V>): void; declare function k5<V>(p: A5<V>): void;
  function f<W extends RP<any>>(props: SP<W> & { children?: string }) {
    const o = { ...props, cb: (v: any) => {} };
    const c0: A4<Ex<W>> = o;
    const c5: A5<Ex<W>> = o;
    const c1: A1<Ex<W>> = o;
    const c2: A2<Ex<W>> = o;
    const c3: A3<Ex<W>> = o;
    k4<Ex<W>>({ ...props, cb: (v: any) => {} });
    k5<Ex<W>>({ ...props, cb: (v: any) => {} });
    k1<Ex<W>>({ ...props, cb: (v: any) => {} });
    k2<Ex<W>>({ ...props, cb: (v: any) => {} });
    k3<Ex<W>>({ ...props, cb: (v: any) => {} });
  }
}
namespace N5 {
  type Om<T, K extends keyof any> = T extends any ? Pick<T, Exclude<keyof T, K>> : never;
  interface RP<V> { value?: V; multi?: boolean; id?: string; cb?(v: V): void }
  type Ex<T> = T extends RP<infer U> ? U : never;
  interface P<T> { value?: T; cb?(v: T | undefined): void }
  interface K { key?: string }
  function f<W extends RP<any>>(a: Om<W, keyof W & "value"> & { n: number }, b: Om<Om<W, "multi">, "value"> & { n: number }, c: Om<Om<W, "multi">, keyof Om<W, "multi"> & "value"> & { n: number }, d: Ex<W> , e: Om<Om<W, "multi">, keyof Om<W, "multi"> & keyof P<Ex<W>>>, g: P<Ex<W>>) {
    const a1: { n: number } & K = a;
    const b1: { n: number } & K = b;
    const c1: { n: number } & K = c;
    const d1: { n: number } & K = { ...e, n: 1 };
    const e1: { n: number } & K = { ...g, n: 1 };
    const f1: { n: number } & K = { ...e, ...g, n: 1 };
  }
}
