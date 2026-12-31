// Type arguments inferred from array literal arguments, and members of generic mapped types.
namespace N1 {
  type P = { a: number; b: string };
  declare function k1<T, K extends keyof T>(o: T, ks: readonly K[]): K;
  const a1: null = k1({ a: 1, b: "x" }, ["a"]);
  declare function k2<T, K extends keyof T>(o: T, ks: readonly K[]): Omit<T, K>;
  const a2: null = k2({ a: 1, b: "x" }, ["a"]);
  declare function k3<T, K extends keyof T>(o: T, ks: readonly K[]): Exclude<keyof T, K>;
  const a3: null = k3({ a: 1, b: "x" }, ["a"]);
  declare function k4<T, K extends keyof T>(o: T, ks: K): Omit<T, K>;
  const a4: null = k4({ a: 1, b: "x" }, "a");
  declare function k5<K extends keyof P>(ks: K): Omit<P, K>;
  const a5: null = k5("a");
  declare function k6<T, K extends keyof T>(o: T, ks: readonly K[]): Pick<T, K>;
  const a6: null = k6({ a: 1, b: "x" }, ["a"]);
  declare function k7<T, K extends string>(o: T, ks: readonly K[]): Exclude<K, "z">;
  const a7: null = k7({ a: 1, b: "x" }, ["a", "z"]);
  function g1<T extends { id: string; x: number }>(r: Omit<T, "id">) { r.x.toFixed(); r.id; r.zz; }
  function g2<T extends { id: string; x: number }>(r: Pick<T, "id">) { r.id.trim(); r.x; }
  function g3<T extends { id: string; x: number }>(r: Partial<T>) { r.id?.trim(); r.zz; }
  function g4<T, K extends string>(r: Record<K, T>, k: K) { r[k]; r.zz; }
}
namespace N2 {
  declare function k1<T, K extends keyof T>(o: T, ks: readonly K[]): K;
  const a1: null = k1({ a: 1, b: "x" }, ["a"]);
  declare function k2<T, K extends keyof T>(o: T, ks: K[]): K;
  const a2: null = k2({ a: 1, b: "x" }, ["a"]);
  declare function k3<T, K extends keyof T>(o: T, ...ks: K[]): K;
  const a3: null = k3({ a: 1, b: "x" }, "a");
  declare function k4<K extends string>(ks: K[]): K;
  const a4: null = k4(["a"]);
  declare function k5<K extends string>(ks: readonly K[]): K;
  const a5: null = k5(["a"]);
  const p = { a: 1, b: "x", c: true }; const a6: null = k1(p, ["a", "b"]);
  interface U { id: string; n: number } declare const u: U; const a7: null = k1(u, ["id"]);
  declare function k8<K extends "a" | "b" | "c">(ks: readonly K[]): K; const a8: null = k8(["a", "b"]);
  declare function k9<T, K extends keyof T>(ks: readonly K[], o: T): K; const a9: null = k9(["a"], p);
  const pk = <T extends object, K extends keyof T>(o: T, ks: K[]): Pick<T, K> => null!; pk(p, ["a"]).b; pk(p, ["a"]).a.toFixed();
  k1(p, ["zz"]); k1(p, ["a", "zz"]);
}
namespace N3 {
  function before<T extends object>(o: T) { return { id: 1, ...o }; }
  const n1: null = before({ a: "x" });
  function plain() { return { id: 1 }; }
  const n2: null = plain();
  const n3: null = (() => ({ id: 1 }))();
  type A = { k: "a"; v: string } & { v: number };
  declare const a: A; a.v; const n4: null = a.v; a.w;
}
namespace N4 {
  type LetterMap = { A: string; B: number };
  type LC<K extends keyof LetterMap> = { [P in K]: { letter: Record<P, LetterMap[P]>; caller: (x: Record<P, LetterMap[P]>) => void } }[K];
  function call<K extends keyof LetterMap>({ letter, caller }: LC<K>): void { caller(letter); }
  type M = { a: { name: "a"; v: number }; b: { name: "b"; v: string } };
  function g<K extends keyof M>(m: M, k: K) { const { name, v } = m[k]; const s: string = name; v.toFixed(); return name; }
  function h<T extends { p: { q: number } }>(t: T) { const { q } = t["p"]; q.trim(); const { p: { q: z } } = t; z.trim(); const { p, ...o } = t; p.q.toFixed(); o.p; }
}
namespace N5 {
  type EM = { click: { x: number }; key: { code: string } };
  type Nm<K extends keyof EM> = { [P in K]: { readonly name: P } }[K];
  declare function r1<K extends keyof EM>(evs: Nm<K>[]): K;
  const a1: null = r1([{ name: "click" }]);
  declare function r2<K extends keyof EM>(evs: Nm<K>): K;
  const a2: null = r2({ name: "click" });
  declare function r3<K extends keyof EM>(evs: { name: K }[]): K;
  const a3: null = r3([{ name: "click" }]);
  declare function r4<T>(evs: { name: T; f: (x: T) => void }[]): T;
  const a4: null = r4([{ name: 1, f: x => x.toFixed() }]);
  declare function r5<T>(evs: { name: T; f: (x: T) => void }): T;
  const a5: null = r5({ name: 1, f: x => x.toFixed() });
}
namespace N6 {
  declare function k1<T, K extends keyof T>(o: T, ks: readonly K[]): K;
  declare function k2<T, K extends keyof T>(o: T, ks: K): K;
  const p = { a: 1, b: "x", c: true };
  const x1 = k1(p, ["a", "b"]); const y1: "a" | "b" = x1; const z1: "a" = x1;
  const x2 = k2(p, "a"); const y2: "a" = x2;
  const w1: "a" = k1(p, ["a"]); const w2: "a" = k2(p, "a"); const w3: "a" = k1(p, ["b"]);
  type EM = { click: { x: number }; key: { code: string } };
  type Ev<K extends keyof EM> = { [P in K]: { readonly name: P; readonly callback: (ev: EM[P]) => void } }[K];
  declare function r1<K extends keyof EM>(evs: Ev<K>[]): K;
  const a1 = r1([{ name: "click", callback: ev => ev.x }]); const b1: "click" = a1;
  const a2 = r1([{ name: "click", callback: ev => ev.x }, { name: "key", callback: ev => ev.code }]); const b2: "click" | "key" = a2;
}
namespace N7 {
  declare function r3<K extends string>(evs: { name: K }[]): K;
  const a3: "a" | "b" = r3([{ name: "a" }, { name: "b" }]);
  declare function r4<T>(evs: { v: T }): T; declare const u: { v: number } | { v: string };
  const a4: null = r4(u);
  declare function r5<T>(evs: { v: T }[]): T;
  const a5: null = r5([{ v: 1 }, { v: 2 }]); const a6 = r5([{ v: 1 }, { v: "x" }]);
}
