// Calls that leave type parameters to their defaults.
type R1<C> = C extends string ? string : C;
type V = undefined;
class E1<C extends V | string> {
	constructor(private c: R1<C>) { }
}
new E1(undefined as V);
new E1("" as string);
new E1("" as string | V);
class E2<C extends V | string> {
	constructor(c: R1<C>) { }
}
new E2(undefined as V);
declare class E3<C extends V | string> {
	constructor(c: R1<C>);
}
new E3(undefined as V);
new E3("");
class E4<C> {
	constructor(c: R1<C>) { }
}
new E4(1);
new E4("");
function e5<C>(c: R1<C>) { }
e5(1);
e5("");
class E6<C> {
	constructor(c: C extends string ? string : C) { }
}
new E6(1);
