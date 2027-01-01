// Enum members in returns, objects, arrays and classes.
export {};
enum St {
	Idle,
	Busy,
	Done
}
const t = ["a", 1, St.Idle] as const;
let t0 = t[0];
t0 = "b";
let t2 = t[2];
t2 = St.Busy;
const o = { k: "a", s: St.Idle } as const;
let k = o.k;
k = "b";
let s = o.s;
s = St.Done;
type KK = typeof o.k;
let c = "x" as const;
c = "y";
const n = { c: "x" as const, e: St.Idle as const };
n.e = St.Busy;
let e2 = St.Idle as const;
e2 = St.Busy;
function mk() { return { st: St.Idle, go() { this.st = St.Busy; } }; }
const mm = mk();
mm.st = St.Done;
function pick(b: boolean) { if (b)
	return St.Idle; return St.Busy; }
const pp = pick(true);
if (pp === St.Done) { }
function one() { return St.Idle; }
const o1 = one();
if (o1 === St.Done) { }
const ar = () => St.Idle;
if (ar() === St.Busy) { }
const xs = [1, 2].map(() => St.Idle);
xs.push(St.Busy);
class J {
	state = St.Idle;
	is() { return this.state === St.Idle; }
	set(s: St) { this.state = s; }
	run() { this.state = St.Busy; if (this.state !== St.Busy)
		return 1; }
}
const j = new J();
j.state = St.Done;
switch (j.state) {
	case St.Done: break;
}
const r: Record<St, string> = { [St.Idle]: "", [St.Busy]: "", [St.Done]: "" };
r[j.state];
const red = [1].reduce((a, x) => (x ? St.Busy : a), St.Idle);
function eq<T>(a: T, b: T) { return a === b; }
declare const any: St;
eq(St.Idle, any);
eq(any, St.Idle);
eq(St.Idle, St.Busy);
function nx(s = St.Idle): St { return s === St.Idle ? St.Busy : St.Done; }
const mp = new Map<string, St>([["a", St.Idle]]);
const mq = new Map([["a", St.Idle], ["b", St.Busy]]);
mq.set("c", St.Done);
const cc = true ? St.Idle : St.Busy;
const ob = { x: Math.random() > 1 ? St.Idle : St.Busy };
ob.x = St.Done;
const w: {
	s: St.Idle;
} = { s: St.Idle };
w.s = St.Busy;
let l = [St.Idle];
l = [St.Busy];
const f = { s: St.Idle, ...{ q: St.Busy } };
f.q = St.Done;
const z: 0 = xs;
const zz: 0 = { s: St.Idle };
const a1 = St.Idle + 1;
const a2 = St.Idle | St.Busy;
let flags = St.Idle;
flags |= St.Busy;
if (flags & St.Busy) { }
`${St.Idle}`;
[10, 20][St.Busy];
const tup: [
	string,
	number
] = ["a", 1];
tup[St.Busy].toFixed();
