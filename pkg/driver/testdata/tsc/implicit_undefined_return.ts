// A function that may end without a return gives undefined.
export {};
function lv(n: number) { if (n > 1)
	return "high"; return "low"; }
let b = lv(1);
b = "low";
b = "zzz";
let c = lv(1);
c = "zzz";
let d: string = "a";
d = lv(1);
d = "q";
let e = lv(1);
if (e === "high") {
	e = "zzz";
}
function opt(n: number) { if (n)
	return 1; }
const o: 0 = opt(1);
opt(1).toFixed();
const ar = (n: number) => { if (n)
	return 1; };
const o2: 0 = ar(1);
class K {
	m(n: number) { if (n)
		return 1; }
}
const o3: 0 = new K().m(1);
const fe = function (n: number) { if (n)
	return 1; };
const o4: 0 = fe(1);
async function as(n: number) { if (n)
	return 1; }
const o5: 0 = as(1);
const ob = { m(n: number) { if (n)
		return 1; } };
const o6: 0 = ob.m(1);
function sw(n: number) { switch (n) {
	case 1: return 1;
	default: throw 1;
} }
const o7: 0 = sw(1);
function lp(n: number) { while (true) {
	if (n)
		return 1;
} }
const o8: 0 = lp(1);
function tr(n: number) { try {
	return n;
}
catch {
	return 2;
} }
const o9: 0 = tr(1);
function ex(n: "a" | "b") { switch (n) {
	case "a": return 1;
	case "b": return 2;
} }
const oa: 0 = ex("a");
const ys = [1, 2].map((n) => { if (n)
	return 1; });
const ob2: 0 = ys;
