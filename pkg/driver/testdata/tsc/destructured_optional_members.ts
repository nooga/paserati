// An optional member is possibly undefined in its binding, unless a default stands in.
interface U {
	name?: string;
	n: number;
	deep?: {
		x?: number;
	};
	list?: number[];
}
declare const u: U;
let { name } = u;
name = undefined;
let { n = 1, list = [] } = u;
list.push(1);
n.toFixed();
export {};
function f({ name = "a", n, deep: { x = 1 } = {} }: U) { name.trim(); x.toFixed(); }
function g({ name: nm }: U) { const s: string | undefined = nm; if (nm === undefined)
	return 1; return nm.trim(); }
function h({ name, ...rest }: U) { return name ? name.trim() : rest.n; }
const { deep: { x: dx = 2 } = { x: 1 } } = u;
dx.toFixed();
for (let { name } of [u]) {
	name = undefined;
}
let a: string | undefined;
({ name: a } = u);
let b: string;
({ name: b = "x" } = u);
[u].map(({ name = "x" }) => name.trim());
[u].forEach(({ name: q }) => { let z = q; z = undefined; });
const { name: maybe } = u;
const { length } = maybe ?? "";
