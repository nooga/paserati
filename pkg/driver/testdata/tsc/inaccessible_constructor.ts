// new of a private constructor is any.
// @target: es2015
// @declaration: true
class C {
	private constructor() { }
}
var c = new C(); // error C is private
var r: () => void = c.constructor;
class C2 {
	private constructor(x: number);
	private constructor(x: any) { }
}
var c2 = new C2(); // error C2 is private
var r2: (x: number) => void = c2.constructor;
class S {
	private static i?: S;
	private constructor(public n: number) { }
	static get(): S { return S.i ??= new S(1); }
}
S.get().n;
const s = new S(2);
s.foo;
