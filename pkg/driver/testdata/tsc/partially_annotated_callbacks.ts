// Annotated callback parameters are inferred from before the others get types.
declare function f<T, U>(cb: (x: T, y: T, z: U) => void, u?: U): [T, U];
const a: 1 = f((x: string, y, z) => { y.nope; const n: 1 = z; });
const b: 1 = f((x: string, y, z) => { y.nope; const n: 1 = z; }, 5);
const c: 1 = f((x: string, y: number, z) => {});
declare function g<K extends string, V>(cb: (k: K, k2: K, v: V[]) => V): [K, V];
const d: 1 = g((k: "a" | "b", k2, v) => { const n: 1 = k2; return 1; });
const e: 1 = g((k, k2, v: string[]) => { const n: 1 = k2; return v[0]; });
const h: 1 = g((k: "a", k2, v: string[]) => 5);
declare function o<T, R>(o: { m: (t: T, u: T) => R; n: (r: R, t: T) => void }): [T, R];
const i: 1 = o({ m: (t: string, u) => { u.nope; return 5; }, n: (r, t) => { r.nope; t.nope; } });
const j: 1 = o({ m(t: string, u) { u.nope; return 5; }, n(r, t) { r.nope; t.nope; } });
declare function p<T extends { a: number }>(cb: (t: T, u: T) => void): T;
const k: 1 = p((t: { a: number; b: string }, u) => { u.b.nope; });
p((t: { b: string }, u) => { u.nope; });
[1, 2].map((x: number, i) => { i.nope; return "a"; }).nope;
declare function q<T>(cb: (x?: T, y?: T) => void): T; const l: 1 = q((x?: string, y) => { y.nope; });
