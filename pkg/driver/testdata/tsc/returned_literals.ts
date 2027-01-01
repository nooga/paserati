// Functions that return one of several literals.
export {};
type Lv = "high" | "low";
function lv(n: number) { if (n > 1)
	return "high"; return "low"; }
const a: Lv = lv(1);
let b = lv(1);
b = "low";
b = "zzz";
const c = lv(2);
let d = c;
d = "zzz";
function code(n: number) { switch (n) {
	case 1: return 200;
	case 2: return 404;
	default: return 500;
} }
const st: 200 | 404 | 500 = code(1);
function mix(n: number) { if (n)
	return "x"; return n; }
const m1: "x" | number = mix(1);
function opt(n: number) { if (n)
	return "x"; }
const o1: "x" | undefined = opt(1);
async function as(n: number) { if (n)
	return "a"; return "b"; }
const p1: Promise<"a" | "b"> = as(1);
function bt(n: number) { if (n)
	return true; return false; }
const b1: 0 = bt(1);
function tr(n: number) { if (n)
	return true; return "no"; }
const t1: 0 = tr(1);
const ob = { f(n: number) { if (n)
		return "a"; return "b"; }, g: (n: number) => { if (n)
		return "a"; return "b"; } };
const o2: "a" | "b" = ob.f(1);
const o3: "a" | "b" = ob.g(1);
class K {
	f(n: number) { if (n)
		return "a"; return "b"; }
	get s() { return this.f(1) === "a" ? "on" : "off"; }
}
const k1: "a" | "b" = new K().f(1);
const k2: "on" | "off" = new K().s;
function one() { return "a"; }
const n1: "a" = one();
function same(n: number) { if (n)
	return "a"; return "a"; }
const n2: "a" = same(1);
const ws = [1, 2].map((n) => (n > 1 ? "big" : "small"));
const w1: ("big" | "small")[] = ws;
ws.push("zzz");
const wt = [1, 2].map((n) => { if (n > 1)
	return "big"; return "small"; });
const w2: ("big" | "small")[] = wt;
const w3 = [1].map((n) => "q");
const w4: 0 = w3;
const w5 = [1].map((n) => ({ k: n > 1 ? "big" : "small", j: "x" }));
const w6: 0 = w5;
function rec(n: number) { return { s: n > 1 ? "up" : "down", v: "x" }; }
const r1: 0 = rec(1);
function num(n: number) { if (n)
	return 1; return n; }
const u1: 0 = num(1);
function nul(n: number) { if (n)
	return "x"; return null; }
const u2: "x" | null = nul(1);
let u3 = nul(1);
u3 = "y";
function* gen() { yield "a"; return "b"; }
const g1: 0 = gen();
function* gen2(n: number) { if (n) {
	yield "a";
	return 1;
} yield "b"; return 2; }
const g2: 0 = gen2(1);
const obj2 = { x: lv(1), y: one() };
obj2.x = "zzz";
obj2.y = "q";
const arr = [lv(1)];
arr.push("zzz");
class F {
	s = lv(1);
	t = one();
	u = Math.random() > 1 ? "a" : "b";
	readonly r = Math.random() > 1 ? "a" : "b";
}
new F().s = "zzz";
new F().t = "zzz";
new F().u = "zzz";
const z9: 0 = new F().r;
