// Tuples for the array parameter of a generic function.
declare function g<T>(m: T[]): T;
declare function h<T>(m: readonly T[], x: T): T;
declare function k<T extends string>(m: readonly T[]): T;
declare const t1: [
	"a",
	"b"
];
declare const t2: [
	number,
	string
];
declare const t3: readonly [
	"a",
	1
];
const r1: 0 = g(t1);
const r2: 0 = g(t2);
const r3: 0 = k(["a", "b"] as const);
const r4: 0 = h(t3, "a");
const r5: 0 = k(t1);
const r6: 0 = g(["a", 1]);
const r7: 0 = g(["a", "b"]);
const r8: 0 = h(["a", "b"] as const, "c");
const r9: 0 = k(["a", "b"]);
const q1: 0 = g([{ a: 1 }, { b: 2 }] as const);
g([{ a: 1 }, { b: 2 }]);
declare const t4: [
	1,
	2
];
const q2: 0 = g(t4);
const q3: 0 = h(t4, 3);
