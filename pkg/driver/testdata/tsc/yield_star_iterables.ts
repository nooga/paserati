// yield* over one of several iterables.
declare const ai: AsyncIterable<number>, i: Iterable<string>, u: AsyncIterable<number> | Iterable<string>, m: number[] | AsyncGenerator<string>;
async function* a() { yield* ai; yield* i; }
async function* b() { yield* u; }
async function* c() { yield* m; }
async function* d<T>(s: AsyncIterable<T> | Iterable<T>): AsyncGenerator<T> { yield* s; }
const z1: 0 = a();
const z2: 0 = b();
const z3: 0 = c();
function* h(x: Iterable<number> | string[]) { yield* x; }
const z4: 0 = h([]);
