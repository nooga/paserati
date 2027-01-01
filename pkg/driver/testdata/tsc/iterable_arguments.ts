// Array literals for iterable parameters hold tuples.
type El = undefined | string;
type Relax<C extends El> = C extends string ? string : C;
declare function mk<C extends El>(x: Relax<C>): C;
mk(undefined as undefined);
mk("" as string);
const z0: 0 = mk(undefined);
declare class Elem<C extends El> {
	constructor(x: Relax<C>);
	c: C;
}
new Elem(undefined as undefined);
new Elem("" as string);
new Elem("" as string | undefined);
const z1: 0 = new Elem("x");
declare function dm<K, V>(i: Iterable<[
	K,
	V
]> | undefined): Map<K, V>;
dm([["1", 2]]);
declare function dn<K, V>(i: Iterable<[
	K,
	V
]>): Map<K, V>;
dn([["1", 2]]);
declare function dr<K, V>(i?: readonly [
	K,
	V
][]): Map<K, V>;
dr([["1", 2]]);
interface O<D, C> {
	data?: D;
	computed?: C;
}
declare function c1<D, C>(o: O<D, C>): [
	D,
	C
];
const z2: 0 = c1({ data: { hello: "" } });
declare class Cm<D, C> {
	constructor(o: O<D, C>);
	get<K extends keyof (D & C)>(key: K): (D & C)[K];
	d: D;
	c: C;
}
const c = new Cm({ data: { hello: "" } });
c.get("hello");
const z3: 0 = c;
const z4: 0 = c.d;
const z5: 0 = c.c;
c.get("nope");
