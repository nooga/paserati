// expect: ok
// A union keeps members that differ only inside a type operator or in the
// arguments of a generic declared further down.
type Pair = Later<string> | Later<number>;
type Later<T> = { v: T };
const a: Pair = { v: "s" };
const b: Pair = { v: 1 };
function f<T, U>(k: keyof T | keyof U, x: { [K in keyof T]: 1 } | { [K in keyof T]: 2 }) { return k; }
"ok";
