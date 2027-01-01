// flatMap of a class that names itself.
export {};
abstract class Opt<T> {
	abstract unwrap(): T;
	flat<U>(f: (v: T) => Opt<U>): Opt<U> { return f(this.unwrap()); }
	static of<T>(v: T): Opt<T> { return null!; }
}
declare const s: Opt<number>;
const p1: 0 = s.flat(n => Opt.of(n));
interface IOpt<T> {
	u(): T;
	flat<U>(f: (v: T) => IOpt<U>): IOpt<U>;
}
declare function iof<T>(v: T): IOpt<T>;
declare const i: IOpt<number>;
const p2: 0 = i.flat(n => iof(n));
const p3: 0 = i.flat(n => iof("a"));
class C<T> {
	constructor(public v: T) { }
	flat<U>(f: (v: T) => C<U>): C<U> { return f(this.v); }
}
const p4: 0 = new C(1).flat(n => new C("a"));
class E<T> {
	constructor(public v: T) { }
	flat<U>(f: (v: T) => E<U>): E<U> { return f(this.v); }
	static of<T>(v: T) { return new E(v); }
}
const p5: 0 = new E(1).flat(n => E.of("a"));
abstract class F<T> {
	abstract u(): T;
	flat<U>(f: (v: T) => F<U>): F<U> { return null!; }
}
declare function fof<T>(v: T): F<T>;
declare const f: F<number>;
const p6: 0 = f.flat(n => fof(n));
declare const fs: F<string>;
const p7: 0 = f.flat(n => fs);
const p8: 0 = f.flat<string>(n => fs);
