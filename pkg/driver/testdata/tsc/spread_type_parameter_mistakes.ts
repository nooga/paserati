// What is wrong with the results of spreading a type parameter or taking a rest from one.
namespace N1 {
  function a1<T extends object>(o: T): T { return { ...o, id: 1 }.id; }
  function a2<T extends object, U extends object>(a: T): T & U { return { ...a }; }
  function a3<T extends { id: string }>(o: T): T { const { id, ...r } = o; return r; }
  function a4<T extends { id: string }>(o: T) { const { id, ...r } = o; return r.id; }
  function a5<T extends object>(o: T) { return { ...o }; }
  a5({ a: 1 }).b;
  function a6<T extends { id: string }>(o: T) { const { id, ...r } = o; return r; }
  a6({ id: "a", y: 1 }).id; a6({ id: "a", y: 1 }).y.trim();
  function a7<T extends object>(o: T) { return { ...o, id: 1 }; }
  a7({ a: 1 }).id.trim();
  function a8<T>(o: Partial<T>): T { return { ...o }; }
  function a9<T extends { n: number }>(o: T): T { return { ...o, n: "s" }; }
  function b1<T>(o: T) { const { ...r } = o; return r; }
  function b2<T extends number>(o: T) { return { ...o }; }
  function b3<T extends { id: string }>(o: T) { const r = { ...o }; r.nope; r.id.toFixed(); }
  function b4<T extends { id: string }>({ id, ...r }: T) { r.id; r.zz; }
}
namespace N2 {
  type Opt<T> = { v?: T; label?: string };
  type H<T, O = Opt<T> | Opt<T>[]> = (n: O | null) => void;
  interface RP<V> { value?: V; multi?: boolean; id?: string; cb?: H<V> }
  type Ex<T> = T extends RP<infer U> ? U : never;
  interface P<T> { value?: Opt<T> | T; cb?(v: Opt<T> | undefined): void }
  type Om<T, K extends keyof any> = T extends any ? Pick<T, Exclude<keyof T, K>> : never;
  type Ov<T, U> = Om<T, keyof T & keyof U> & U;
  type SP<W extends RP<any>> = Ov<Om<W, "multi">, P<Ex<W>>>;
  declare function take<V>(p: { cb?: H<V> }): void;
  function f<W extends RP<any>>(props: SP<W> & { children?: string }) {
    take<Ex<W>>({ ...props, cb: (v: any) => {} });
    take<Ex<W>>({ ...props, cb: v => {} });
    const o = { ...props, cb: (v: any) => {} };
    const n1: null = o.cb;
    const n2: null = props.cb;
    const n3: { cb?: H<Ex<W>> } = o;
  }
  function g<W extends { a: string }>(p: Omit<W, "a"> & { cb?(v: string): void } & { c?: number }, q: W & { x: number }) {
    const o = { ...p, cb: (v: number | null) => {} };
    const n1: null = o.cb; const n2: null = o;
    const q1 = { ...q, x: "s" }; const n3: null = q1; const n4: null = q1.x;
    const q2 = { ...q, y: 1, ...{ x: "s" } }; const n5: null = q2; const n6: null = q2.x;
  }
}
namespace N3 {
  function f<T extends { id: string }>(t: T) {
    let z = { ...t, n: 1, s: "a", o: { k: "x" } };
    z.n = 2; z.s = "b"; z.o.k = "y"; z.n = "x";
    const y = { ...t, n: 1 }; y.n = 2;
    const w = { ...t, id: 1 }; const wi: null = w.id;
    const l = { ...t, k: "a" as const }; const lk: null = l.k;
    return { ...t, n: 1 };
  }
  let r = f({ id: "a" }); r.n = 3; const rn: null = r.n;
}
namespace N4 {
  declare const b: { x: number };
  const a = { ...b, n: 1 }; a.n = 2; const a1: null = a;
  function f() { return { ...b, n: 1, k: "s" }; } const f1: null = f(); f().n = 3;
  function g<T extends object>(t: T) { return { ...t, n: 1, o: { k: "s" } }; } const g1: null = g(b);
  function h<T extends object>(t: T) { const r = { ...t, n: 1 }; const r1: null = r; r.n = 2; return r; } const h1: null = h(b);
  const i = <T extends object>(t: T) => ({ ...t, n: 1 }); const i1: null = i(b);
  function j<T extends object>(t: T) { return { ...t, n: 1 as const }; } const j1: null = j(b);
  type K = "a" | "b"; declare const k: K;
  function l<T extends object>(t: T) { return { ...t, k, n: 1 as 1 }; } const l1: null = l(b);
}
