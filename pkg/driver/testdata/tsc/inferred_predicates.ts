// A function whose one return is a condition that decides its parameter's
// type is a type guard without saying so.
type S = { k: "a"; v: number } | { k: "b"; e: string } | { k: "c"; v: string; opt?: number };
declare const ss: S[];
declare const ro: readonly S[];
declare const s: S;
declare const xs: (string | number | null | undefined)[];

const a1: number[] = ss.filter(s => s.k === "a").map(s => s.v);
const a2: ({ k: "b"; e: string } | { k: "c"; v: string; opt?: number })[] = ss.filter(s => s.k !== "a");
const a3: ({ k: "a"; v: number } | { k: "b"; e: string })[] = ss.filter(s => { return s.k === "a" || s.k === "b"; });
const a4: ({ k: "a"; v: number } | { k: "c"; v: string; opt?: number })[] = ss.filter(s => "v" in s);
const a5: { k: "b"; e: string }[] = ss.filter(function (s) { if (s.k === "a") throw 1; return s.k === "b"; });
const a6: { k: "a"; v: number }[] = ro.filter(s => { const ok = s.k === "a"; return ok; });
const n1: (string | number | undefined)[] = xs.filter(x => x !== null);
const n2: (string | number)[] = xs.filter(x => x != null);
const n3: string[] = xs.filter(x => typeof x === "string");
const n4: number[] = xs.filter(x => !(typeof x === "string" || x == null));

// Not when a value of the narrower type can fail the condition, or the
// parameter is another value by then.
const w1: (string | number)[] = xs.filter(x => !!x);
const w2: string[] = xs.filter(x => typeof x === "string" && x.length > 1);
const w3: { k: "a"; v: number }[] = ss.filter(s => s.k === "a" && s.v > 1);
const w4: { k: "a"; v: number }[] = ss.filter(x => { x = s; return x.k === "a"; });
const w5: { k: "a"; v: number }[] = ss.filter(s => { if (s.k === "a") return true; return false; });
const w6: { k: "a"; v: number }[] = ss.filter((s): boolean => s.k === "a");
const w7: { k: "a"; v: number }[] = ss.filter(async s => s.k === "a");
const w8: { k: "a"; v: number }[] = ss.filter(({ k }) => k === "a");
const w9: { k: "c"; v: string; opt?: number }[] = ss.filter(s => s.k === "c" && s.opt !== undefined);

const f1: { k: "b"; e: string } | undefined = ss.find(s => s.k === "b");
const f2: { k: "a"; v: number } | undefined = ro.findLast(s => s.k === "a");
const f3: { k: "a"; v: number } | undefined = ss.find(s => s.k === "a" && s.v > 1);
if (ss.every(s => s.k === "a")) ss.map(s => s.v.toFixed());
if (ss.some(s => s.k === "a")) ss.map(s => s.v);

const isA = (s: S) => s.k === "a";
function isB(s: S) { return s.k === "b"; }
const o = { isA(s: S) { return s.k === "a"; }, isB: (s: S) => s.k === "b" };
class K { isA(s: S) { return s.k === "a"; } static isB(s: S) { return s.k === "b"; } }
const notA = (s: S) => !isA(s);
if (isA(s)) s.v.toFixed(); else s.v;
if (isB(s)) s.e.trim(); else s.v;
if (o.isA(s)) s.v.toFixed();
if (o.isB(s)) s.e.trim();
if (new K().isA(s)) s.v.toFixed();
if (K.isB(s)) s.e.trim();
if (notA(s)) s.v; else s.v.toFixed();

// Its call is a boolean.
let b = isA(s);
b = false;
const str: string = isA(s);
const fn: string = isA;
const mapped: string = ss.map(isA);
export {};
