// Functions typed by a union, and this in object literals.
export {};
enum St {
	Idle,
	Busy,
	Done
}
const o = { st: St.Idle, k: "a", n: 1, b: true, u: null as null | string, go() { this.st = St.Busy; this.k = "b"; this.n = 2; this.b = false; this.u = "x"; this.k = 1; }, get s() { return this.st === St.Done ? 1 : 2; }, set s(v) { this.n = v; this.st = St.Done; } };
o.st = St.Done;
const p = { mode: Math.random() > 1 ? "a" : "b", set(m: string) { this.mode = m; this.mode = 3; } };
type F = (() => "foo") | (() => "bar");
const f: F = () => "bar";
const g: F = () => "baz";
const h: ((x: number) => "a") | ((x: number) => "b") = (x) => "a";
const i: F = function () { return "foo"; };
const q: {
	a: F;
} = { a: () => "foo" };
const rs: ((x: number) => number[]) | ((x: number) => string[]) = (x) => [x.nope];
