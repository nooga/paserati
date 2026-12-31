// Generic functions passed as arguments, each statement with mistakes that
// show what the call comes to.
declare function list<T>(a: T): T[];
declare function box<V>(x: V): { value: V };
function identity<T>(x: T): T { return x; }
function first<T>(xs: T[]): T | undefined { return xs[0]; }
function keyed<T extends { id: string }>(x: T): T { return x; }
const compose = <A, B, C>(f: (a: A) => B, g: (b: B) => C) => (a: A) => g(f(a));
function memoize<A extends unknown[], R>(fn: (...args: A) => R): (...args: A) => R { return fn; }
const lists: string[][] = [1, 2].map(list);
const boxed: { value: string[] } = compose(list, box)(1);
const same: string = memoize(identity)(1);
memoize(first)(5);
memoize(keyed)({ n: 1 });
const missing = memoize(keyed)({ id: "a" }).n;
const stays: null = memoize(list);
const arrayMap = <T, U>(f: (x: T) => U) => (a: T[]) => a.map(f);
const eachInArray: <A>(a: A[]) => A[][] = arrayMap(x => { const n: null = x; return [x]; });
const plain: <A>(a: A[]) => A[] = arrayMap(x => [x]);

function local<T>(x: T, ps: Promise<T>[]) {
  const y = x;
  const n: null = y;
  y();
  const all = Promise.all([x, 1]);
  const m: null = all;
}
async function settled<T>(ps: Promise<T>[]) {
  const [a, b] = await Promise.all([ps, 1]);
  const n: null = b;
  for (const r of await Promise.allSettled(ps)) {
    r.nope;
    if (r.status === "rejected") r.value;
  }
}
type Boxes<T> = { [K in keyof T]: { v: T[K] } };
function mapped<T>(d: Boxes<[T, 1]>, e: Boxes<T[]>) {
  const n: null = d;
  const s: string = d.length;
  const m: null = e;
  const o: null = e[0].v;
}
