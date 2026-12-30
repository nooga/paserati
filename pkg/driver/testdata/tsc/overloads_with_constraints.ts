// An argument that violates a type parameter's constraint does not fit the overload.
interface Some { _z: unknown }
interface S extends Some { s: 1 } interface N extends Some { n: 1 }
declare const s: S; declare const n: N;
interface Tup<T extends readonly Some[]> { t: T }
declare function tuple<T extends readonly [Some, ...Some[]]>(items: T, params?: string): Tup<T>;
declare function tuple<T extends readonly [Some, ...Some[]], R extends Some>(items: T, rest: R): Tup<T>;
declare function tuple(items: []): Tup<[]>;
const t1: Tup<[S, N]> = tuple([s, n]);
const t2: Tup<[N, S]> = tuple([s, n]); // error
type Flat<T> = { [K in keyof T]: T[K] } & {};
type ToEnum<T extends string | number> = Flat<{ [k in T]: k }>;
interface En<T extends Readonly<Record<string, string | number>>> { e: T; out: T[keyof T] }
declare function en<const T extends readonly string[]>(v: T, p?: string): En<ToEnum<T[number]>>;
declare function en<const T extends Readonly<Record<string, string | number>>>(v: T, p?: string): En<T>;
const e1: "a" | "b" = en(["a", "b"]).out;
const e2: "a" = en(["a", "b"]).out; // error
const e3: "x" | 2 = en({ q: "x", w: 2 }).out;
en(["a"]).e.a;
en(["a"]).e.b; // error
