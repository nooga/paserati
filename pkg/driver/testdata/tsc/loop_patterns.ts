// Patterns in the heads of for-of loops.
type S = {
	k: "a";
	v: number;
} | {
	k: "b";
	v: string;
};
declare const ss: S[];
declare const m: Map<string, {
	a?: number;
	b: [
		x: number,
		y?: string
	];
}>;
for (const { k, v } of ss) {
	if (k === "a")
		v.toFixed();
	else
		v.trim();
	const z: 0 = v;
}
for (const [key, { a = 1, b: [x, y = "s"], ...rest }] of m) {
	const z: 0 = a;
	const w: 0 = y;
	const r: 0 = rest;
	const q: 0 = key;
	x.trim();
}
for (const { nope } of ss) { }
for (const [a] of [1, 2]) { }
for (const { length } of ["a"])
	length.trim();
for (let { k: kind, v: val } of ss) {
	kind = "b";
	val = 1;
	val = true;
}
declare const u: ({
	a: number;
} | undefined)[];
for (const { a } of u) { }
for (const { a } of u.filter(x => x !== undefined))
	a.trim();
for (const [i, e] of ["a"].entries()) {
	i.trim();
	e.toFixed();
}
for (const [k, v] of Object.entries({ a: 1 })) {
	k.toFixed();
}
for (const [a, ...bs] of [[1, 2]]) {
	const z: 0 = bs;
}
for (const [a, [b = 2] = []] of [] as [
	number,
	number[]?
][]) {
	const z: 0 = b;
}
declare const ps: [
	S,
	S
][];
for (const [{ k }, { v }] of ps) {
	k.trim();
	v.trim();
}
for (const { a: { b: { c: d } } } of [{ a: { b: { c: 1 } } }])
	d.trim();
for (const { a, a: b } of [{ a: 1 }])
	b.trim();
