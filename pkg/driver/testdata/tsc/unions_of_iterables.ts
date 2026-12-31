// Loops and patterns over a union of iterables.
declare const a: Set<number> | string[];
for (const x of a) {
	const n: null = x;
}
declare const b: Map<string, number> | [
	boolean
];
for (const x of b) {
	const n: null = x;
}
declare const c: readonly number[] | Set<string>;
for (const x of c) {
	const n: null = x;
}
declare const d: string[] | undefined;
for (const x of d ?? [])
	x.trim();
declare const g: string[] | number[];
const [q, ...r] = g;
const n1: null = q;
declare const h: readonly string[] | string[];
const [w] = h;
w.trim();
declare const i: Iterable<number> | null;
for (const x of i ?? [])
	x.toFixed();
const [z] = a;
function f(xs: Iterable<string> | string[]) { for (const x of xs)
	x.trim(); return [...xs].map(x => x.trim()); }
