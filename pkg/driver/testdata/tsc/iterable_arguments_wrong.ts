// Iterable parameters, more.
declare function dn<K, V>(i: Iterable<[
	K,
	V
]>): Map<K, V>;
declare function di<T>(i: Iterable<T>): T;
declare function dj<T>(i: Iterable<T[]>): T;
declare function dk<T>(i: Iterable<{
	a: T;
}>): T;
declare const ps: [
	string,
	number
][];
declare const m: Map<string, number>;
const z1: 0 = dn(ps);
const z2: 0 = di([1]);
const z3: 0 = dj([[1]]);
const z4: 0 = dk([{ a: 1 }]);
const z5: 0 = dn([["a", 1]]);
const z6: 0 = dn(m);
const z7: 0 = di(new Set([1]));
const z8: 0 = di("abc");
const z9: 0 = di(m);
const y1: 0 = dn([["a", 1], ["b", 2]]);
dn([[1, 2], ["a", 1]]);
dn([1]);
function* gen() { yield ["a", 1] as [
	string,
	number
]; }
const y2: 0 = dn(gen());
