// A rest element is inferred from all that is left of a tuple.
export {};
declare function f0<T, U>(x: [
	T,
	...U[]
]): [
	T,
	U
];
f0([1, "hello", true]);
f0([1, 2, 3]);
const r = f0([1, "a", "b"]);
const q: 0 = r;
f0([1, "a", true, null]);
declare function f1<T, U extends string>(x: [
	T,
	...U[]
]): [
	T,
	U
];
const s = f1([1, "a", "b"]);
const s0: 0 = s;
declare function f2<U>(x: [
	number,
	...U[]
], y: U): U;
f2([1, "a"], "b").length;
f2([1, "a"], 2);
const k: 0 = f2([1, { a: 1 }, { a: 2 }], { a: 3 });
