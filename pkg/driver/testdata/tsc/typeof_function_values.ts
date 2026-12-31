// Variables, parameters and members typed by `typeof f`.
function f1(s: string) { }
function f2(s?: string) { }
function f3(...s: string[]) { }
var u: typeof f1 | typeof f2;
u("");
const n: null = u;
declare let v: typeof f1 | typeof f2;
v("");
const n2: null = v;
var w: typeof f1;
w("");
let z: {
	a: typeof f1;
	b: (typeof f1)[];
} = { a: f1, b: [] };
z.a("");
z.b[0]("");
const n3: null = z;
function g1(cb: typeof f1 | typeof f2, d: Parameters<typeof f2>) { cb(""); d[0]; }
g1(f1, ["a"]);
class Q {
	c: typeof f1 | typeof f3 = f1;
	r() { this.c("a"); }
}
