// Classes over a class whose base is wired once variables have types.
declare const V: {
	new <T>(v: T): {
		v: T;
		me(): T;
	};
	make(): string;
};
class A<T> extends V<T> {
	own() { return this.v; }
}
class C<T> extends A<T[]> {
	first() { return this.v[0]; }
	nope1() { return this.zip; }
}
class D extends C<number> {
	d() { return this.first().toFixed() + this.own().length; }
}
new C<string>(["a"]).first().trim();
new C<string>(["a"]).nope;
new D([1]).nope;
new D([1]).v[0].toFixed();
D.make().trim();
D.zap;
const c: C<string> = new C<string>(["x"]);
c.me()[0].trim();
c.me().trim();
class Holder {
	d = new D([1]);
	c!: C<string>;
	run() { return this.c.first().trim() + this.d.v[0].toFixed() + this.d.zork; }
}
