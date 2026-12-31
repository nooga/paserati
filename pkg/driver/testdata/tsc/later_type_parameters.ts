// Constraints naming a later parameter, and constructor on any object.
type Keys<T, N extends number> = N extends 1 ? keyof T : never;
type E<T, K extends Keys<T, N> = never, N extends number = 4> = [
	T,
	K,
	N
];
type E2<K extends Keys<{
	a: 1;
}, N>, N extends number> = [
	K,
	N
];
function f<K extends Keys<{
	a: 1;
}, N>, N extends number>(k: K, n: N) { }
type E3<A extends B, B extends string> = [
	A,
	B
];
interface I<K extends Keys<{
	a: 1;
}, N>, N extends number> {
	k: K;
}
class C<K extends Keys<{
	a: 1;
}, N>, N extends number> {
	k!: K;
}
type Bad<K extends Keys<{}, S>, S extends string> = K;
({}).constructor;
const d = { a: 1 };
const n: null = d.constructor;
interface Z {
	a: 1;
}
declare const z: Z;
z.constructor.name.trim();
class Q {
}
new Q().constructor;
type P1 = Pick<[
	number
], "length">;
const p1: P1 = { length: 2 };
const l: [
	1,
	2
]["length"] = 3;
const l2: [
	1,
	2?
]["length"] = 3;
const l3: [
	1,
	...2[]
]["length"] = 3;
declare const x: [
	1,
	2
];
const ln: null = x.length;
if (x.length === 3) { }
"a".constructor;
[1].constructor;
(1).constructor;
(() => 1).constructor;
class W {
	constructor(public a = 1) { }
	clone(): this { return new (this.constructor as any)(this.a); }
	name() { return this.constructor.name; }
}
const e = new Error("x");
e.constructor.name;
const o: {} = { a: 1 };
const cc: {
	constructor: string;
} = { constructor: "a" };
function isPlain(v: object) { return v.constructor === Object; }
const lit: {
	a: 1;
} = { a: 1 };
lit.constructor === Object;
