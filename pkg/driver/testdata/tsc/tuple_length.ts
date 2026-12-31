// The length of a tuple is a literal, and narrows a union of tuples.
declare const a: [
	string
] | [
	string,
	number
];
if (a.length === 2) {
	a[1].toFixed();
}
else {
	a[0].trim();
	a[1];
}
function f(...args: [
	string
] | [
	string,
	number
]) { if (args.length === 1) {
	args[0].trim();
}
else {
	args[1].toFixed();
} switch (args.length) {
	case 1: return 1;
	case 2: return args[1].toFixed();
} }
type Len<T extends readonly unknown[]> = T["length"];
type Tup<N extends number, A extends unknown[] = [
]> = A["length"] extends N ? A : Tup<N, [
	...A,
	1
]>;
const t: Tup<3> = [1, 1, 1];
const u: Tup<3> = [1, 1];
type Add<A extends number, B extends number> = [
	...Tup<A>,
	...Tup<B>
]["length"];
const five: Add<2, 3> = 5;
const six: Add<2, 3> = 6;
const p = [1, 2] as const;
let n = p.length;
n = 3;
const q: [
	number,
	number
] = [1, 2];
for (let i = 0; i < q.length; i++)
	q[i].toFixed();
let len = q.length;
len++;
const e: [
] = [];
if (e.length === 0) { }
const g: {
	length: number;
} = q;
function h(xs: [
	number,
	...number[]
]) { return xs.length > 1 ? xs[1] : xs[0]; }
const half = q.length / 2;
type Last<T extends unknown[]> = T extends [
	...infer _,
	infer L
] ? L : never;
const w: [
	number,
	string?
] = [1];
if (w.length === 2)
	w[1].trim();
if (w.length > 1) { }
const arr = q.length === 2 ? 1 : 2;
