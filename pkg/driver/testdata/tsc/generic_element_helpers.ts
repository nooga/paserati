// Everyday generic helpers over T[K], all valid.
// everyday generic helpers, all valid
type Listener<T> = (v: T) => void;
class Emitter<E extends Record<string, unknown[]>> {
  private map: { [K in keyof E]?: ((...a: E[K]) => void)[] } = {};
  on<K extends keyof E>(k: K, f: (...a: E[K]) => void): this { (this.map[k] ??= []).push(f); return this; }
  on2<K extends keyof E>(k: K, f: (...a: E[K]) => void) { const l = this.map[k] || []; l.push(f); this.map[k] = l; }
  off<K extends keyof E>(k: K, f: (...a: E[K]) => void) { const l = this.map[k]; if (!l) return; this.map[k] = l.filter(g => g !== f); const i = l.indexOf(f); if (i >= 0) l.splice(i, 1); }
  emit<K extends keyof E>(k: K, ...a: E[K]) { this.map[k]?.forEach(f => f(...a)); const l = this.map[k]; if (l) for (const f of l) f(...a); }
}
interface State { count: number; name: string; tags: string[]; user?: { id: number } }
class Store { private s: State = { count: 0, name: "", tags: [] }; private ls: { [K in keyof State]?: Listener<State[K]>[] } = {};
  get<K extends keyof State>(k: K): State[K] { return this.s[k]; }
  set<K extends keyof State>(k: K, v: State[K]) { if (this.s[k] === v) return; const old = this.s[k]; this.s[k] = v; this.s = { ...this.s, [k]: v }; }
  patch(p: Partial<State>) { for (const k of Object.keys(p) as (keyof State)[]) { const v = p[k]; if (v !== undefined) { String(v); } } Object.assign(this.s, p); }
}
function groupBy<T, K extends keyof T>(xs: T[], k: K): Map<T[K], T[]> { const m = new Map<T[K], T[]>(); for (const x of xs) { const g = m.get(x[k]); if (g) g.push(x); else m.set(x[k], [x]); } return m; }
function sortBy<T, K extends keyof T>(xs: T[], k: K) { return [...xs].sort((a, b) => a[k] < b[k] ? -1 : a[k] > b[k] ? 1 : 0); }
function pluck<T, K extends keyof T>(xs: T[], k: K): T[K][] { return xs.map(x => x[k]); }
function setAll<T extends object>(t: T, u: Partial<T>) { for (const k in u) { const v = u[k]; if (v !== undefined) t[k] = v as T[typeof k]; } (Object.keys(u) as (keyof T)[]).forEach(k => { t[k] = u[k]!; }); }
function clone<T extends object>(o: T): T { const r = {} as T; for (const k in o) r[k] = o[k]; for (const k of Object.keys(o) as Array<keyof T>) r[k] = o[k]; return r; }
function defaults<T extends object, D extends Partial<T>>(o: T, d: D): T & D { const r: any = { ...o }; for (const k in d) if (r[k] === undefined) r[k] = d[k]; return r; }
function isKey<T extends object>(o: T, k: PropertyKey): k is keyof T { return k in o; } function look<T extends object>(o: T, k: string) { if (isKey(o, k)) return o[k]; return undefined; }
const units = { s: 1, m: 60, h: 3600 } as const; type Unit = keyof typeof units; function secs(n: number, u: Unit) { return n * units[u]; } const all = (Object.keys(units) as Unit[]).map(u => units[u] + 1);
const handlers = { a: (x: number) => x + 1, b: (x: number) => x * 2 }; function run(k: keyof typeof handlers, n: number) { return handlers[k](n).toFixed(); } let which: "a" | "b" = Math.random() > 0.5 ? "a" : "b"; handlers[which](1);
const col: Record<"red" | "blue", string> = { red: "#f00", blue: "#00f" }; for (const c of ["red", "blue"] as const) { col[c].toUpperCase(); col[c] = "x"; col[c] += "y"; }
function memo<A extends string, R>(f: (a: A) => R) { const c: Partial<Record<A, R>> = {}; return (a: A): R => { const h = c[a]; if (h !== undefined) return h as R; const r = f(a); c[a] = r; return r; }; }
type Shapes = { circle: { r: number }; sq: { w: number } }; const area: { [K in keyof Shapes]: (s: Shapes[K]) => number } = { circle: s => s.r, sq: s => s.w }; function calc<K extends keyof Shapes>(k: K, s: Shapes[K]) { return area[k](s) + 1; }
type Vec = [number, number, number]; const v: Vec = [1, 2, 3]; for (const i of [0, 1, 2] as const) { v[i] += 1; v[i].toFixed(); } function ax(a: 0 | 1 | 2) { return v[a] * 2; }
const cfg = { a: 1, b: "x", c: true }; function show(k: keyof typeof cfg) { const x = cfg[k]; if (typeof x === "string") x.trim(); else if (typeof x === "number") x.toFixed(); else x === true; switch (typeof cfg[k]) { case "string": break; } }
function each<T extends Record<string, any>>(o: T) { Object.keys(o).forEach(k => { o[k].foo; }); for (const k in o) { o[k].bar; if (o.hasOwnProperty(k)) o[k]; } (Object.entries(o) as [keyof T, T[keyof T]][]).map(([k, x]) => x.y); }
function deepGet<T, A extends keyof T, B extends keyof T[A]>(t: T, a: A, b: B): T[A][B] { return t[a][b]; } function deepSet<T, A extends keyof T, B extends keyof T[A]>(t: T, a: A, b: B, x: T[A][B]) { t[a][b] = x; }
function merge<T extends object, U extends object>(a: T, b: U) { const r = { ...a, ...b }; for (const k in b) { (r as any)[k] = b[k]; } return r; } class M<T extends { id: number }> { by: { [K in keyof T]?: Map<T[K], T> } = {}; idx<K extends keyof T>(k: K, x: T) { let m = this.by[k]; if (!m) { m = new Map(); this.by[k] = m; } m.set(x[k], x); return this.by[k]!.get(x[k]); } }
