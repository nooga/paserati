// Array literals passed for a [...T].
function tup<T extends unknown[]>(t: [
	...T
]): T { return t as T; }
const [a, b] = tup(["x", 1]);
a.trim();
b.toFixed();
b.trim();
const n0: null = tup(["a", 1]);
function all<T extends unknown[]>(ps: [
	...{
		[K in keyof T]: Promise<T[K]>;
	}
]): Promise<T> { return Promise.all(ps) as any; }
all([Promise.resolve(1), Promise.resolve("a")]).then(([x, y]) => { x.toFixed(); y.trim(); x.trim(); });
function ro<T extends readonly unknown[]>(t: readonly [
	...T
]): T { return t as any; }
const n1: null = ro(["a", 1]);
const arr = ["a", "b"];
const n2: null = tup(arr);
const n3: null = tup([...arr, 1]);
const n4: null = tup([]);
function lit<T extends string[]>(...t: [
	...T
]): T { return t; }
const n5: null = lit("a", "b");
function lit2<T extends string[]>(t: [
	...T
]): T { return t; }
const n6: null = lit2(["a", "b"]);
function head<H, T extends unknown[]>(t: [
	H,
	...T
]): H { return t[0]; }
head([1, "a"]).toFixed();
function rec<T extends unknown[]>(t: [
	...T
], f: (x: T) => void) { f(t); }
rec([1, "a"], x => { x[0].toFixed(); x[1].trim(); x[0].trim(); });
function inner<T extends unknown[]>(t: [
	...T
]) { const u: T = t; const w: [
	...T
] = u; t.length; t.map(x => x); for (const e of t) {
	e;
} const z: unknown[] = t; return tup(t); }
