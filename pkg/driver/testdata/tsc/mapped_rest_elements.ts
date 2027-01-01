// Rest parameters of a mapped tuple type.
export type El = El.V | El.T;
export namespace El {
	export type V = undefined;
	export type T = string;
}
function f<C extends El>(c: C): C { return c; }
const z1: 0 = f("a");
f(1);
class K<C extends El> {
	constructor(readonly c: C) { }
}
const z2: 0 = new K("a");
new K(1);
const e: El = 1;
let x: El = "a";
interface I<C extends El> {
	c: C;
}
type J = I<number>;
class K2 {
	constructor(c: El) { }
	m(e: El) { }
}
new K2(1);
new K2("").m(1);
