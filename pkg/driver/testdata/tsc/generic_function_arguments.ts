// Generic functions passed as arguments, all valid: they are instantiated by
// the parameter they are passed to, or leave the function the call returns
// generic.
declare function list<T>(a: T): T[];
declare function box<V>(x: V): { value: V };
function identity<T>(x: T): T { return x; }
function first<T>(xs: T[]): T | undefined { return xs[0]; }
function pair<A, B>(a: A, b: B): [A, B] { return [a, b]; }
function keyed<T extends { id: string }>(x: T): T { return x; }

const lists: number[][] = [1, 2].map(list);
const later: Promise<string[]> = Promise.resolve("a").then(list);

const compose = <A, B, C>(f: (a: A) => B, g: (b: B) => C) => (a: A) => g(f(a));
function memoize<A extends unknown[], R>(fn: (...args: A) => R): (...args: A) => R { return fn; }

const boxedList = compose(list, box);
const boxed: { value: number[] } = boxedList(1);
const boxedString: { value: string[] } = boxedList("a");
const nested: number[][] = compose(list, list)(1);
const afterArrow: { value: number[] } = compose((x: number) => list(x), box)(1);

const same: number = memoize(identity)(1);
const two: [number, string] = memoize(pair)(1, "a");
const head: number | undefined = memoize(first)([1, 2]);
const kept: number = memoize(keyed)({ id: "a", n: 1 }).n;

declare function pipe<A extends any[], B>(ab: (...args: A) => B): (...args: A) => B;
declare function pipe<A extends any[], B, C>(ab: (...args: A) => B, bc: (b: B) => C): (...args: A) => C;
const piped: { value: string }[] = pipe(box, list)("a");

// The expected type may be generic itself.
const wrapAll: <T>(x: T) => T[] = pipe(list);
const boxAll: <T>(x: T) => { value: T[] } = pipe(list, box);
const boxArrow: <T>(x: T) => { value: T[] } = pipe(x => list(x), box);
const arrayMap = <T, U>(f: (x: T) => U) => (a: T[]) => a.map(f);
const eachInArray: <A>(a: A[]) => A[][] = arrayMap(x => [x]);

// Constraints that mention the parameter itself.
declare function within<T extends { value: T }>(x: T): T;
declare function both<A, B, C, D>(ab: (a: A) => B, cd: (c: C) => D): (a: [A, C]) => [B, D];
const selves = both(within, within);
const more = both(selves, within);
declare function wrap3<A, B, C>(f: (a: A, b1: B, b2: B) => C): (a: A, b1: B, b2: B) => C;
declare function spread<T, U extends T>(t1: T, t2: T, u: U): [T, U];
const spreads = wrap3(spread);

// A variable initialized with a T is a T.
function local<T>(x: T, xs: readonly T[] | T): T[] {
  const y = x;
  let z = y;
  z = x;
  const result: T[] = [z, y];
  result.push(...toArray(xs));
  const id = memoize(identity);
  const back: T = id(x);
  result.push(back);
  return result;
}
declare function toArray<T>(value: T | T[]): T[];
declare function toArray<T>(value: T | readonly T[]): readonly T[];
