// The static members a mixin passes on.
class Foo {
	foo() { }
	static s = 1;
}
type C<T> = new (...a: any[]) => T;
function W<T extends C<Foo>>(B: T) { return class extends B {
	static t(): number { return 1; }
	u() { }
}; }
class T1 extends W(Foo) {
}
T1.t().toFixed();
T1.s.toFixed();
new T1().u();
new T1().foo();
T1.nope;
T1.t().trim();
class T2 extends W(W(Foo)) {
}
T2.s.toFixed();
T2.t();
new T2().nope;
