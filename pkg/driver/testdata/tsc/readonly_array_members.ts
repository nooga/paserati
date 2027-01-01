// A member of a readonly array type can be assigned.
type F = {
	p: readonly string[];
	q: readonly (string | number)[];
	r: ReadonlyArray<string>;
	readonly s: string[];
	t: Readonly<{
		a: 1;
	}>;
	u: readonly [
		1,
		2
	];
};
declare let f: F;
f.p = ["a"];
f.q = [1];
f.r = [];
f.s = [];
f.t = { a: 1 };
f.u = [1, 2];
f.p[0] = "x";
f.q = 1;
interface G {
	p: readonly string[];
	q: readonly (string | number)[];
}
declare let g: G;
g.p = [];
g.q = [];
declare const fs: readonly F[];
fs[0].p = [];
declare const fa: F[];
fa[0].p = [];
fa[0].q = [];
class K {
	p: readonly string[] = [];
	q: readonly number[] = [];
	m() { this.p = ["a"]; this.q = [...this.q, 1]; }
}
new K().p = [];
const o = { p: [] as readonly string[] };
o.p = ["x"];
type P = {
	path: readonly (string | number)[];
	message: string;
};
declare const ps: P[];
ps[0].path = [];
ps[0].path = 1;
