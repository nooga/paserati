class Range implements Iterable<number> { constructor(private n: number) {} *[Symbol.iterator]() { for (let i = 0; i < this.n; i++) yield i; } }
class Range2 implements Iterable<number> { [Symbol.iterator](): Iterator<number> { let i = 0; return { next: () => i < 3 ? { value: i++, done: false } : { value: undefined, done: true } }; } }
class It implements Iterator<string> { private i = 0; next(): IteratorResult<string> { return this.i++ < 2 ? { value: "a", done: false } : { value: undefined, done: true }; } }
class ItIt implements IterableIterator<string> { next(): IteratorResult<string> { return { value: "a", done: false }; } [Symbol.iterator]() { return this; } }
class ItIt2 implements IterableIterator<string> { next(...a: [] | [any]): IteratorResult<string, any> { return { value: "a", done: false }; } [Symbol.iterator](): IterableIterator<string> { return this; } return?(v?: any): IteratorResult<string, any> { return { value: v, done: true }; } }
class AIt implements AsyncIterable<number> { async *[Symbol.asyncIterator]() { yield 1; } }
class AIt2 implements AsyncIterator<number> { async next(): Promise<IteratorResult<number>> { return { value: 1, done: false }; } }
class AIt3<T> implements AsyncIterableIterator<T> { constructor(private xs: T[]) {} async next(): Promise<IteratorResult<T>> { const v = this.xs.shift(); return v === undefined ? { value: undefined, done: true } : { value: v, done: false }; } [Symbol.asyncIterator]() { return this; } }
class Def<T> implements PromiseLike<T> { constructor(private p: Promise<T>) {} then<A = T, B = never>(f?: ((v: T) => A | PromiseLike<A>) | null, r?: ((e: any) => B | PromiseLike<B>) | null): PromiseLike<A | B> { return this.p.then(f, r); } }
class Def2<T> implements Promise<T> { constructor(private p: Promise<T>) {} readonly [Symbol.toStringTag] = "Def2";
  then<A = T, B = never>(f?: ((v: T) => A | PromiseLike<A>) | null, r?: ((e: any) => B | PromiseLike<B>) | null): Promise<A | B> { return this.p.then(f, r); }
  catch<B = never>(r?: ((e: any) => B | PromiseLike<B>) | null): Promise<T | B> { return this.p.catch(r); } finally(f?: (() => void) | null): Promise<T> { return this.p.finally(f); } }
class AL implements ArrayLike<string> { readonly length = 1; readonly [n: number]: string; }
class E1 implements Error { name = "E1"; message = ""; stack?: string; }
class RM<K, V> implements ReadonlyMap<K, V> { private m = new Map<K, V>(); get size() { return this.m.size; } has(k: K) { return this.m.has(k); } get(k: K) { return this.m.get(k); }
  forEach(cb: (v: V, k: K, m: ReadonlyMap<K, V>) => void) { this.m.forEach(cb); } entries() { return this.m.entries(); } keys() { return this.m.keys(); } values() { return this.m.values(); } [Symbol.iterator]() { return this.m[Symbol.iterator](); } }
class PP implements Partial<{ a: number; b: string }> { a = 1; }
class PK implements Pick<{ a: number; b: string }, "b"> { b = "x"; } class OM implements Omit<{ a: number; b: string }, "b"> { a = 2; } class RC implements Record<"x" | "y", number> { x = 1; y = 2; }
class RO implements Readonly<{ a: number }> { a = 1; } class RQ implements Required<{ a?: number }> { a = 1; }
interface Repo<T, ID = string> { find(id: ID): Promise<T | undefined>; all(): Promise<T[]>; save(t: T): Promise<void> }
class MemRepo<T extends { id: string }> implements Repo<T> { private m = new Map<string, T>(); async find(id: string) { return this.m.get(id); } async all() { return [...this.m.values()]; } async save(t: T) { this.m.set(t.id, t); } }
class UserRepo extends MemRepo<{ id: string; n: number }> implements Repo<{ id: string; n: number }> { async count() { return (await this.all()).length; } }
interface Functor<A> { map<B>(f: (a: A) => B): Functor<B> } class Opt<A> implements Functor<A> { constructor(private a: A | null) {} map<B>(f: (a: A) => B): Opt<B> { return new Opt(this.a === null ? null : f(this.a)); } }
type Ctor<T = {}> = new (...a: any[]) => T; type Listener<E extends Record<string, any>> = { on<K extends keyof E>(k: K, f: (e: E[K]) => void): void; emit<K extends keyof E>(k: K, e: E[K]): void };
class Bus<E extends Record<string, any>> implements Listener<E> { private h: { [K in keyof E]?: ((e: E[K]) => void)[] } = {}; on<K extends keyof E>(k: K, f: (e: E[K]) => void) { (this.h[k] ??= []).push(f); } emit<K extends keyof E>(k: K, e: E[K]) { this.h[k]?.forEach(f => f(e)); } }
interface Cmp<T> { compareTo(o: T): number } class Ver implements Cmp<Ver> { constructor(readonly n: number) {} compareTo(o: Ver) { return this.n - o.n; } }
interface Fluent<S> { set(k: string): S } class FB implements Fluent<FB> { set(k: string) { return this; } } abstract class AB implements Repo<number> { abstract find(id: string): Promise<number | undefined>; abstract all(): Promise<number[]>; abstract save(t: number): Promise<void>; }
namespace NS { export interface Shape<T> { area(): T } export namespace In { export interface P { p: string } } } class Sq implements NS.Shape<number>, NS.In.P { p = ""; area() { return 1; } }
class Disp implements Disposable, AsyncDisposable { [Symbol.dispose]() {} async [Symbol.asyncDispose]() {} }
interface Handler<Q, S extends { ok: boolean } = { ok: true }> { handle: (q: Q) => S | Promise<S> } class HH implements Handler<string> { handle = async (q: string) => ({ ok: true as const }); }
class WM implements WeakKeyLike<object> { has(o: object) { return true; } } interface WeakKeyLike<K extends object> { has(k: K): boolean }
class Sch<T> implements StandardLike<T> { readonly "~standard": StandardLike.Props<T> = { version: 1, validate: v => ({ value: v as T }) }; } interface StandardLike<T> { readonly "~standard": StandardLike.Props<T> } declare namespace StandardLike { interface Props<T> { version: 1; validate: (v: unknown) => { value: T } } }
export {};
