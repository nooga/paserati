interface S { id: string; n: number } declare const d: { s: S[] } | undefined; declare function useMemo<T>(f: () => T, deps: unknown[]): T; declare function useState<T>(i: T | (() => T)): [T, (v: T) => void];
const m1 = useMemo(() => new Map(d?.s.map((s) => [s.id, s])), []); m1.get("a")?.n.foo;
const [l1] = useState<Set<string>>(new Set()); const m2 = new Map(d?.s.map((s) => [s.id, s])); m2.get("a")?.n.foo;
const names = new Map<object, string>(Object.entries({ a: Array, b: Map }).map(([n, c]) => [c.prototype, n]));
const m3 = new Map(([["a", 1], ["b", 2]] as [string, number][]).filter((x) => x[1]).map(([a, b]) => [a, `${b}`] as [string, string]).concat(d ? [["x", "y"] as [string, string]] : []));
type Line = [string] | [string, string]; const c1 = ([["a", 1]] as [string, number][]).map(([a, b]) => [a, `${b}`] as Line).concat(d ? [["x", "y"] as Line] : []).concat(d ? [] : [["There"]]);
const by = new Map<string, Set<string>>(); const common = by.get("a") ?? new Set(); const s1: string[] = [...common].sort().slice(0, 2); common.size;
function pf(o: { string?: unknown }) { const st = o.string instanceof Set ? o.string : new Set(); const k = new Set([...st]); return k; }
const u1 = new URL("a"); declare function fu(u: string | URL): void; fu(u1); fu(new URL("x", "y"));
async function ld(l: string): Promise<{ a: 1 }> { const module = await import(`./x/${l}.ts`); const dict = Object.values(module).find((v): v is { a: 1 } => Boolean(v)); if (!dict) throw 1; return dict; }
const ST = Object.freeze({ A: "a", B: "b", C: "c" } as const); type M = { type: typeof ST.A | typeof ST.B }; declare const ty: string;
function nm(): M { if (ty === ST.A || ty === ST.B) { return { type: ty }; } throw 1; } function ns(): M { switch (ty) { case ST.A: case ST.B: return { type: ty }; } throw 1; }
const RU: { [k: string]: { m?: { s?: boolean; g: number }; b?: { s?: boolean; g: number } } } = {}; for (const [cue, r] of Object.entries(RU)) { for (const st of [r.m, r.b]) { if (!st || st.s) continue; st.g.foo; } }
const am = new Map([1, 2].map((r) => [String(r), { id: 1, status: "x" }])); const fb = am.get("x") ?? null; fb?.status.foo; class Msg { f() { const f = new FormData(document.createElement("form")); f.get("x"); } }
