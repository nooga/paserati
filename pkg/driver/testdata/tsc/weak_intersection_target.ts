// Weak types that are intersections.
namespace N1 {
  interface A { a?: string } interface B { b?: number } interface K { key?: string }
  declare const x: { a: string; z: number }; declare const y: { q: string }; declare const z: { a: string } & { b: string }; declare const w: { a: string } & { q: number };
  declare const v: { r: string } & { q: number }; declare const f: () => void; declare const e: {}; declare const n: number;
  const x1: A & B = x; const y1: A & B = y; const z1: A & B = z; const w1: A & B = w; const v1: A & B = v; const f1: A & B = f; const e1: A & B = e; const n1: A & B = n;
  const x2: A & B & K = { ...x }; const x3: A & B = { a: "", c: 1 }; const x4: Readonly<A> & Readonly<B> = x; const x5: Readonly<A> & Readonly<B> = y;
}
namespace N2 {
  type S = { useStart?: boolean }; type E = { useEnd?: boolean }; type SE = S & E;
  interface I { prefix?: string }
  type C = SE & I;
  declare const err: { error?: number }; declare const ok: SE;
  declare function t(c: C): void; const cs: C[] = [];
  t(err); cs.push(err); cs.push(ok, err); const c: C = err; const d: C[] = [err]; const e: { c: C } = { c: err };
  function r(): C { return err; }
}
