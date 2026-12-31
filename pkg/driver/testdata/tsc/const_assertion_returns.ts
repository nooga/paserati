// A literal asserted const keeps its type when returned.
declare function th<R>(f: () => R): R;
const a: "t" = th(() => "t" as const);
const b = th(() => "t" as const);
const b1: "t" = b;
declare function th2<R>(f: () => R | Promise<R>): Promise<R>;
async function f() { const c = await th2(() => "t" as const); const d: "t" = c; const e = await th2(() => ({ k: "t" as const })); const g: "t" = e.k; const h = await th2(() => "t"); const i: "t" = h; }
declare class P<T> {
	then<A = T, B = never>(ok?: ((v: T) => A | PromiseLike<A>) | null, no?: ((e: any) => B | PromiseLike<B>) | null): P<A | B>;
	val: T;
}
declare const p: P<void>;
const j: "t" = p.then(() => "t" as const).val;
const x = p.then(() => "t" as const);
const x1: "t" = x.val;
const k = p.then(() => "t").val;
const l: "t" = k;
type Lv = "lo" | "hi";
declare const lv: Lv;
const m = th(() => lv);
const n: Lv = m;
const o = p.then(() => lv).val;
const q: Lv = o;
const r = Promise.resolve("a" as const);
const s: Promise<"a"> = r;
const cond = th(() => Math.random() > 1 ? "a" as const : "b" as const);
const t: "a" | "b" = cond;
const arr = [1, 2].map(() => "z" as const);
const arr1: "z"[] = arr;
const w = [1].map(n => ({ kind: "k" as const, n }));
const w1: "k" = w[0].kind;
