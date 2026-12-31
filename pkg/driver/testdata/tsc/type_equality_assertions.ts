// Whether two types are the same, asked as test libraries do (expect-type,
// and so vitest): of two generic functions returning a conditional type.
type Not<T extends boolean> = T extends true ? false : true;
type IsNever<T> = [T] extends [never] ? true : false;
type Eq<L extends boolean, R extends boolean> = L extends true ? R : Not<R>;
type Args<A extends boolean, X extends boolean> = Eq<A, X> extends true ? [] : ["mismatch"];
type Same<L, R> = (<T>() => T extends (L & T) | T ? true : false) extends <T>() => T extends (R & T) | T ? true : false ? IsNever<L> extends IsNever<R> ? true : false : false;
interface E<A> { eq<X>(...m: Args<Same<A, X>, true>): true; ext<X>(...m: Args<A extends X ? true : false, true>): true }
declare function ex<A>(a: A): E<A>;
interface U { id: number; name: string }
declare const u: U;
const a1: 1 = null! as Same<U, U>; const a2: 1 = null! as Same<U, { id: 1 }>; const a3: 1 = null! as Args<Same<U, U>, true>; const a4: 1 = null! as Same<{ a: number }, { a: number }>; const a5: 1 = null! as Same<{ a: number }, { a: string }>;
const a6: 1 = null! as Same<U, never>; const a7: 1 = null! as Same<number, number>; const a8: 1 = null! as Same<number, string>; const a9: 1 = null! as Same<any, number>; const b1: 1 = null! as Same<any, any>; const b2: 1 = null! as Same<unknown, any>;
const b3: 1 = null! as Same<{ a: 1 }, { readonly a: 1 }>; const b4: 1 = null! as Same<{ a?: 1 }, { a: 1 | undefined }>; const b5: 1 = null! as Same<string | number, number | string>;
ex(u).eq<U>();
ex(u).eq<{ id: number }>();
ex({ a: 1 }).eq<{ a: number }>();
ex({ a: 1 }).eq<{ a: string }>();
ex(u).ext<{ id: number }>();
ex(u).ext<{ id: string }>();

// Through aliases and an interface, with one argument known before the other.
type Same2<A, X> = Same<A, X>; const c1: 1 = null! as Same2<U, U>; const c2: false = null! as Same2<U, U>; const c3: true = null! as Same2<U, number>;
type G<L> = <T>() => T extends L ? true : false; const g1: G<U> = null! as G<U>; const g2: G<U> = null! as G<number>;
type G2<A, X> = G<A> extends G<X> ? true : false; const g3: false = null! as G2<U, U>; const g4: true = null! as G2<U, number>;
interface M<A> { a<X>(m: Same<A, X>): 1; b<X>(m: Args<Same<A, X>, true>): 1; c: <X>(...m: Args<Same<A, X>, true>) => 1 }
declare const m: M<U>; m.a<U>(true); m.a<U>(false); m.a<number>(false); m.a<number>(true); m.b<U>([]); m.b<number>([]); m.c<U>(); m.c<number>();
