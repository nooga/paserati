declare const xn: number[]; declare const xnn: number[][];
const x: Record<string, number> = { a: 1 }; interface I { a: number; b: number } declare const i: I; enum E { A, B }
const a1: never = Object.values(x); const a2: never = Object.entries(x);
const a3: never = Object.values({ a: 1, b: "x" }); const a4: never = Object.entries({ a: 1, b: "x" });
const a5: never = Object.values(i); const a6: never = Object.entries(i); const a7: never = Object.values(E); const a8: never = Object.values([1, 2]);
const a9: never = Object.values("abc");
const b1: never = Object.fromEntries([["a", 1]]); const b2: never = Object.fromEntries(new Map([["a", 1]])); const b3: never = Object.fromEntries(Object.entries(x));
const b4: never = Object.fromEntries(Object.entries(x).map(([k, v]) => [k, v + 1])); const b5: never = Object.fromEntries([["a", 1], ["b", "x"]]);
const b6: never = Object.fromEntries(new URLSearchParams("a=1")); const b7: Record<string, number> = Object.fromEntries(Object.entries(x).filter(([k]) => k));
const c1: never = Object.freeze({ a: 1, b: [1] }); const c2: never = Object.freeze([1, 2]); const c3: never = Object.freeze(["a"] as const); const c4: never = Object.freeze(() => 1);
const c5: never = Object.freeze({ a: "x", b: { c: "y" } }); const c6: never = Object.freeze({ a: ["x"] }); const c7: never = Object.freeze(new Map<string, number>()); const c8: never = Object.freeze(i); const c9: never = Object.freeze(["a", "b"]);
const d1: never = Object.assign({ a: 1 }, { b: "x" }); const d2: never = Object.assign({}, x, { c: true }); const d3: never = Object.assign(i, { a: "x" });
const d4: never = Object.defineProperty({ a: 1 }, "x", { value: 1 }); const d5: never = Object.getOwnPropertyDescriptors({ a: 1 });
const e1: never = Array.from([1, 2]); const e2: never = Array.from("abc"); const e3: never = Array.from({ length: 3 }); const e4: never = Array.from({ length: 3 }, (_, i) => i * 2);
const e5: never = Array.from(new Set([1]), v => String(v)); const e6: never = Array.from(new Map([["a", 1]])); const e7: never = Array.from(new Map([["a", 1]]).values()); const e8: never = Array.from([1, 2].entries());
const e9: never = Array.from<number>([1]); const e10: never = Array.from(new Map([["a", 1]]), ([k, v]) => ({ k, v })); const e11: never = Array.from({ length: 2 }, () => [0, 1]); const e12: never = Array.from([1, "a"] as const);
const f1: never = xnn.flat(); const f2: never = xn.flat(); const f3: never = xnn.flat(2); const f4: never = xn.concat([2]); const f5: never = xn.concat(2, [3]); const f6: never = xn.concat("a");
const g1: never = xn.flatMap(v => [v, String(v)]); const g2: never = xn.flatMap(v => v); const g3: never = xn.flatMap(v => v > 1 ? [v] : []); const g4: never = xn.flatMap((v, i) => [[v, i]]); const g5: never = xn.flatMap(v => ({ v }));
function gen<T extends object>(t: T) { const g1: never = Object.values(t); const g2: never = Object.entries(t); const g3: never = Object.assign({}, t); const g4: never = Object.freeze(t); const g5: never = Object.assign(t, { q: 1 }); }
function gen2<T>(t: Record<string, T>, ts: T[][]) { const g1: never = Object.values(t); const g2: never = Object.entries(t); const g3: never = ts.flat(); const g4: never = Array.from(ts); }
