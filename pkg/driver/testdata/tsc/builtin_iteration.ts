// The built-in collections, iterables and generators related and inferred by what they hold.
const a1: Iterable<string> = [1]; const a2: Iterable<number> = [1]; const a3: Iterable<string> = "abc"; const a4: Iterable<number> = "abc";
const a5: Iterable<string> = new Set([1]); const a6: Iterable<number> = new Set([1]); const a7: Iterable<[string, number]> = new Map([["a", 1]]); const a8: Iterable<[string, string]> = new Map([["a", 1]]);
const a9: ReadonlySet<string> = new Set([1]); const b1: ReadonlySet<number> = new Set([1]); const b2: ReadonlyMap<string, string> = new Map([["a", 1]]); const b3: ReadonlyMap<string, number> = new Map([["a", 1]]);
const b4: Set<string> = new Set([1]); const b5: Map<string, string> = new Map([["a", 1]]); const b6: Set<string> = new Set(); const b7: Map<string, number> = new Map();
const b9: ArrayLike<number> = [1]; const c1: ArrayLike<string> = "abc"; const c2: ArrayLike<number> = "abc";
function* gen() { yield 1; return "a"; } const c3: Generator<string> = gen(); const c4: Iterable<string> = gen(); const c5: Iterable<number> = gen(); const c6: Generator<number, string> = gen();
async function* agen() { yield 1; return "a"; } const c7: AsyncGenerator<string> = agen(); const c8: AsyncIterable<string> = agen(); const c9: AsyncIterable<number> = agen();
function first<T>(x: Iterable<T>): T { for (const v of x) return v; throw 0; } first([1]).nope; first("abc").nope; first(new Set([1])).nope; first(new Map([["a", 1]])).nope; first(gen()).nope;
function key<K, V>(x: Map<K, V>): [K, V] { throw 0; } key(new Map([["a", 1]]))[0].nope; key(new Map([["a", 1]]))[1].nope;
function rkey<K, V>(x: ReadonlyMap<K, V>): [K, V] { throw 0; } rkey(new Map([["a", 1]]))[0].nope; rkey(new Map([["a", 1]]))[1].nope;
function rset<V>(x: ReadonlySet<V>): V { throw 0; } rset(new Set([1])).nope;
function like<V>(x: ArrayLike<V>): V { throw 0; } like([1]).nope; like("abc").nope;
function pl<V>(x: PromiseLike<V>): V { throw 0; } pl(Promise.resolve(1)).nope;
function aw<V>(x: V | PromiseLike<V>): V { throw 0; } aw(Promise.resolve(1)).nope; aw(1).nope;
function asy<V>(x: AsyncIterable<V>): V { throw 0; } asy(agen()).nope;
function itr<V>(x: Iterator<V>): V { throw 0; } itr(new Set([1]).values()).nope;
declare const wmk: WeakMap<object, { v: number }>; wmk.get({})?.v.nope;
async function f() { (await Promise.resolve(1)).nope; (await Promise.all([1, Promise.resolve("a")]))[1].nope; (await Promise.race([Promise.resolve(1)])).nope; }
Promise.resolve(1).then(x => x.nope); Promise.resolve(1).then(x => "a").then(y => y.nope); Promise.resolve({ a: 1 }).then(({ a }) => a.nope);
