// Intersections with a generic member, as sources of an assignment and read from.
namespace N1 {
  interface T1 { a: string; n: number }
  function f1<W extends { a: string; b: number }>(p: Omit<W, "b"> & { n: number }, q: Pick<W, "a"> & { n: number }, r: W & { n: number }, s: Partial<W> & { n: number }) {
    const a: T1 = p; const b: T1 = q; const c: T1 = r; const d: T1 = s;
  }
  function f2<W extends { key: number }>(p: W & { n: number }, q: Pick<W, "key"> & { n: number }, r: Omit<W, "z"> & { n: number }, s: { n: number; key: number }) {
    const a: { n: number } & { key?: string } = p;
    const b: { n: number } & { key?: string } = q;
    const c: { n: number } & { key?: string } = r;
    const d: { n: number } & { key?: string } = s;
    const e: { n: number } & { kez?: string } = p;
    const f: { n: number } & { kez?: string } = q;
    const g: { n: number } & { kez?: string } = r;
    const h: { n: number } & { kez?: string } = s;
  }
}
namespace N2 {
  type Om<T, K extends keyof any> = T extends any ? Pick<T, Exclude<keyof T, K>> : never;
  interface RP { value?: string; multi?: boolean; id: string }
  function f<W extends RP>(a: Om<W, "multi"> & { n: number }, b: Om<Om<W, "multi">, "value"> & { n: number }, c: Omit<Omit<W, "multi">, "value"> & { n: number }, d: Om<W, "multi" | keyof W>) {
    const a1: { n: number } & { key?: string } = a;
    const b1: { n: number } & { key?: string } = b;
    const c1: { n: number } & { key?: string } = c;
    const a2: { n: number; id: string } = a;
    const b2: { n: number; id: string } = b;
    const c2: { n: number; id: string } = c;
    const a3: { n: number; id: number } = a;
    const b3: { n: number; id: number } = b;
    const c3: { n: number; id: number } = c;
    a.id.trim(); b.id.trim(); c.id.trim(); a.multi; b.multi; c.multi;
  }
}
