// Classes that extend what a curried generic function returns, naming themselves.
declare function Tag<I extends string>(id: I): <Self, Shape>() => {
	new (): {
		readonly id: I;
		readonly shape: Shape;
	};
	of(s: Shape): Self;
};
const t = Tag("Foo");
const n: null = t;
const B = t<{
	q: 1;
}, {
	a: number;
}>();
const n1: null = B;
class F1 extends B {
	m() { return this.shape.a.toFixed(); }
}
F1.of({ a: 1 }).q;
const B2 = Tag("Foo")<{
	q: 1;
}, {
	a: number;
}>();
const n2: null = B2;
class F2 extends Tag("Foo")<{
	q: 1;
}, {
	a: number;
}>() {
}
new F2().id;
class F3 extends Tag("Foo")<F3, {
	a: number;
}>() {
}
new F3().id;
F3.of({ a: 1 }).shape.a.toFixed();
