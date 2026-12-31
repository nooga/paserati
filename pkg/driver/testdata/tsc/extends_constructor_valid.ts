// Repro: valid classes over typed constructors.
interface J<T> {
	v: T;
	get(): T;
}
declare var JC: {
	new <T>(v: T): J<T>;
	prototype: J<any>;
};
class Y extends JC<string> {
	up() { return this.v.toUpperCase() + this.get().trim(); }
}
new Y("a").v.trim();
class Z<T> extends JC<T[]> {
	first() { return this.v[0]; }
}
new Z<number>([1]).first().toFixed();
declare function Tag<I extends string>(id: I): <Self, Shape>() => {
	new (): {
		readonly id: I;
		readonly shape: Shape;
	};
	of(s: Shape): Self;
};
class Foo extends Tag("Foo")<Foo, {
	a: number;
}>() {
	m() { return this.shape.a.toFixed(); }
}
new Foo().id;
Foo.of({ a: 1 }).m();
