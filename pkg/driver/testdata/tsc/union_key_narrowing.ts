// o[k] is narrowed like o.x as long as k cannot change.
interface I { a: number; b: string; c?: boolean; d?: { x: number }; e: string | null }
function f(i: I, k: keyof I, q: "d" | "e", o: { [K in "x" | "y"]?: { v: number } }, p: "x" | "y") {
  if (i[k]) { i[k].toString(); } if (typeof i[k] === "string") { i[k].trim(); } else { i[k].trim(); }
  if (o[p]) o[p].v; o[p].v; o[p]?.v; if (o[p] !== undefined) { o[p].v.toFixed(); } o[p] ??= { v: 1 }; o[p].v; o[p] && o[p].v; const z = o[p] ? o[p].v : 0; if (!o[p]) return; o[p].v;
  o[p] = { v: 2 }; o[p].v; if (!o[p]) { o[p] = { v: 1 }; } o[p].v;
}
function g(o: Partial<Record<"x" | "y", { v: number }>>, p: "x" | "y") { if (!o[p]) { o[p] = { v: 1 }; } o[p].v; const r = o[p]; r.v; p = "x"; }
function g2(o: Partial<Record<"x" | "y", { v: number }>>) { let p: "x" | "y" = "x"; if (o[p]) { o[p].v; } for (const k of ["x", "y"] as const) { if (o[k]) o[k].v; o[k].v; } }
class C { m: { x?: { v: number }; y?: { v: number } } = {}; f(k: "x" | "y") { if (this.m[k]) this.m[k].v; this.m[k].v; if (!this.m[k]) this.m[k] = { v: 1 }; this.m[k].v; if (k in this.m) this.m[k].v; } }
function h<K extends "x" | "y">(o: Partial<Record<"x" | "y", { v: number }>>, k: K) { if (o[k]) o[k].v; o[k].v; const v = o[k]; if (v) v.v; }
function j<T extends object, K extends keyof T>(t: T, k: K) { if (typeof t[k] === "string") t[k].trim(); if (t[k]) t[k].toString(); const v = t[k]; if (typeof v === "function") v(); if (Array.isArray(t[k])) t[k].length; }
const cfg = { a: 1, b: "s", c: [1] }; (Object.keys(cfg) as (keyof typeof cfg)[]).forEach(k => { const v = cfg[k]; if (typeof v === "number") v.toFixed(); else if (typeof v === "string") v.trim(); else v.length; });
const m: { [k: string]: { v: number } | undefined } = {}; declare const s: string; if (m[s]) m[s].v; m[s].v;
switch (s) { case "a": { const w = cfg[s]; const n: null = w; } }
declare const kk: "a" | "b"; if (kk === "a") { cfg[kk].toFixed(); } else cfg[kk].trim();
const tbl = { a: (x: number) => 1, b: (x: string) => 2 }; tbl[kk](1); const t2 = { a: () => 1, b: () => "x" }; const u: null = t2[kk](); const lit = "a"; const u2: null = cfg[lit]; cfg[lit] = "x";
