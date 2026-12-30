// An overload whose type parameter's constraint an argument violates is not
// chosen, and tuples spread through type parameters keep their elements.
// expect: tuple
function kind<T extends readonly string[]>(v: T): "tuple";
function kind<T extends Readonly<Record<string, string | number>>>(v: T): "record";
function kind(v: any): any { return Array.isArray(v) ? "tuple" : "record"; }
function concat<A extends unknown[], B extends unknown[]>(a: [...A], b: [...B]): [...A, ...B] {
  return [...a, ...b];
}
const r: "record" = kind({ q: "x", w: 2 });
// @ts-expect-error
const r2: "tuple" = kind({ q: "x", w: 2 });
// @ts-expect-error
kind({ q: true });
const pair: [number, string] = [1, "a"], single: [boolean] = [true];
const c = concat(pair, single);
const c1: [number, string, boolean] = c;
// @ts-expect-error
const c2: [number, boolean] = c;
// @ts-expect-error
const p: Record<string, string> = "a primitive";
kind(["a"]);
