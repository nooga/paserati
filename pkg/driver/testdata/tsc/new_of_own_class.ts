// new of a generic class inside itself.
class B<T, R = T> {
	constructor(readonly t: T) { }
	map<U>(f: (t: T) => U): B<U, R> { return new B(f(this.t)); }
	m2<U>(u: U): B<U, R> { return new B(u); }
	m3<U>(u: U): B<U, R> { const x: B<U, R> = new B(u); return x; }
	r!: R;
}
class C2<T, R> {
	constructor(readonly t: T) { }
	m2<U>(u: U): C2<U, R> { return new C2(u); }
	r!: R;
}
function q<U, R>(u: U): B<U, R> { return new B(u); }
function q2<U, S>(u: U): B<U, S> { return new B(u); }
