// An index of type never.
type V<T> = T[keyof T]; const a: 1 = null! as V<{}>; const a1: string = null! as V<{}>;
type R<S extends { r?: unknown }> = { [K in keyof S["r"]]: S["r"][K] } extends infer Q ? Q[keyof Q] : unknown;
type U<T> = [T] extends [undefined] ? unknown : T;
const b: 1 = null! as U<R<{ r?: unknown }>>; const c: 1 = null! as R<{ r?: unknown }>; const d: 1 = null! as R<{ r: { a: 5 } }>;
interface Sc { r?: unknown } interface Rp<S extends Sc = Sc, T = U<R<S>>> { t: T; f(...a: unknown extends T ? [p?: T] : [p: T]): void }
declare const r: Rp; const e: 1 = r.t; r.f(); r.f(5); r.f(5, 6); const g: 1 = r;
declare const r2: Rp<{ r: { a: 5 } }>; r2.f(); r2.f(5); r2.f(6);
type E = {}[never]; const h: 1 = null! as E; type E2 = { a: 1 }[never]; const i: 2 = null! as E2;
const j: 1 = null! as Record<string, 5>[never]; const k: 1 = null! as string[][never]; const l: 1 = null! as [1, 2][never]; const m: 1 = null! as string[never];
