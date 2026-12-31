// Enums as keys and as objects.
enum E { A, B } enum S { X = "x", Y = "y" }
interface P<O, T, D> { op: O; t: T; d: D } interface Ev { M: { a: 1 }; N: { a: 2 } }
type G = { [O in E]: O extends E.A ? { [T in keyof Ev]: P<E.A, T, Ev[T]> }[keyof Ev] : P<O, never, never> }[E];
declare const g: G; const n1: null = g; g.nope; const n2: null = g.d; if (g.t === "M") { const n3: null = g.d; }
type R = Record<S, number>; declare const r: R; declare const s: S; const n4: null = r[s]; const n5: null = r[S.X]; type RS = R[S]; const n6: RS = "a";
declare const lab: { [K in E]: string }; declare const e: E; const n7: null = lab[e]; const n8: null = lab[E.A]; lab[e] = 1;
const names: Record<E, string> = { [E.A]: "a", [E.B]: "b" }; const n9: null = names[e]; const na: null = E[e]; const nb: null = E["A"]; declare const ek: keyof typeof E; const nc: null = E[ek];
function f(z: ["aa", number] | ["bb", string], p: [number, string?], arr: ({ v: number } | undefined)[], m: Map<string, number[]>) {
  if (z[0] === "aa") { const n: null = z[1]; } else { const n: null = z[1]; } switch (z[0]) { case "aa": { const n: null = z[1]; } }
  const q: string = p[1] ? p[1] : "x"; if (arr[0]) arr[0].v; arr[0].v; if (typeof z[1] === "string") z[1].trim();
}
interface I { a: number; b?: string; c: { x: number } | null }
function h<K extends keyof I>(i: I, k: K) { const v = i[k]; if (v) v.toString(); v.toString(); if (i[k]) i[k].toString(); if (v !== null && v !== undefined) v.toString(); if (typeof v === "string") v.trim(); v?.toString(); const w = v ?? 1; }
declare function isStr(x: unknown): x is { s: string };
function j<T extends { [k: string]: { s: string } | { n: number } }, K extends keyof T>(t: T, k: K): T[K] { const e = t[k]; if (isStr(e)) { e.s; return e; } if ("n" in e) e.n; return e; }
