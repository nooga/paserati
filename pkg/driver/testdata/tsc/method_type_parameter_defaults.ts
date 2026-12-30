// Type arguments left out take their defaults, in methods too.
interface ZT<O> { _output: O; brand<T extends PropertyKey = PropertyKey, D extends "in" | "out" = "out">(v?: T): [T, D]; }
declare const a: ZT<string>;
const b: 5 = a.brand<"Id">(); // error
const b2 = a.brand<"Id", "in", 5>(); // error
declare function f<A, B = A[]>(a: A): B; const c: 5 = f<string>("x"); // error
declare function g<A, B>(a: A): B; g<string>("x"); // error
