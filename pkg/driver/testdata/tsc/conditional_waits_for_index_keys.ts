// A conditional over T[keyof T] waits for T.
type R<S extends { r?: unknown }> = { [K in keyof S["r"]]: S["r"][K] } extends infer Q ? Q[keyof Q] : unknown;
type R0<S extends { r?: unknown }> = { [K in keyof S["r"]]: S["r"][K] };
type U<T> = [T] extends [undefined] ? unknown : T;
interface Sc { r?: unknown }
function f<S extends Sc>() { const a: 1 = null! as R<S>; const b: 1 = null! as U<R<S>>; const c: 1 = null! as R0<S>; const d: 1 = null! as keyof S["r"]; }
interface A1<S extends Sc, T = U<R<S>>> { t: T } const a: 1 = (null! as A1<Sc>).t; const a2: 1 = (null! as A1<{ r: { a: 5 } }>).t;
interface A2<S extends Sc> { t: U<R<S>> } const b: 1 = (null! as A2<Sc>).t; const b2: 1 = (null! as A2<{ r: { a: 5 } }>).t;
type A3<S extends Sc> = { t: U<R<S>> }; const c: 1 = (null! as A3<Sc>).t; const c2: 1 = (null! as A3<{ r: { a: 5 } }>).t;
type A4<S extends Sc> = U<R<S>>; const d: 1 = null! as A4<Sc>; const d2: 1 = null! as A4<{ r: { a: 5 } }>;
type A5<S extends Sc> = R<S>; const e: 1 = null! as A5<Sc>; const e2: 1 = null! as A5<{ r: { a: 5 } }>;
type N<T> = never extends T ? [T] extends [never] ? "never" : "no" : 2; const n: 1 = null! as N<A5<Sc>>;
