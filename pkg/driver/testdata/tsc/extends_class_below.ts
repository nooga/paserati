// A generic base class below its use.
class A extends B<string> {
	f() { return this.v.trim(); }
}
class B<T> {
	constructor(public v: T) { }
}
new A("x").v.toFixed();
declare const V: {
	new <T>(v: T): {
		v: T;
	};
};
class D extends V<string> {
}
class E extends D {
	g() { this.nope; return this.v.length; }
}
new E("x").nope2;
new E(1);
