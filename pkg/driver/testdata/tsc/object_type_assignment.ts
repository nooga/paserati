declare function foo<T>(x: T, a: (x: T) => string, b: (x: T) => string): (x: T) => T;
const r3 = foo(null, (x: Object) => '', (x: string) => '');
declare function foo2<T, U>(x: T, a: (x: T) => U, b: (x: T) => U): (x: T) => U;
const r4 = foo2(null, (x: Object) => '', (x: string) => '');
const q: { a: number } = new Object(); const q2: Number = new Object(); const q3: number = new Object(); const q4: string[] = new Object(); const q5: { a?: 1 } = new Object();
class K { x = 1 } const q6: K = new Object(); const q7: () => void = new Object(); declare const ob: Object; const q8: K = ob;
declare let any1: any; if (any1 instanceof Object) any1.foo; else any1.foo; if (any1 instanceof Function) any1.foo; if (any1 instanceof Array) any1.foo; if (any1 instanceof String) any1.foo;
declare const un: string | Function | { a: 1 }; if (un instanceof Function) un(); else un; if (un instanceof Object) un.zz;
