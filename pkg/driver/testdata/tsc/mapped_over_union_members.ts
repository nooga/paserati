// A homomorphic mapped type over a union with a mapped member.
type P<T> = { [K in keyof T]?: T[K][] };
declare const a: P<string | { [K in string]: number }>;
const n1: number = a;
const g = <T, U>(x: P<T | string>) => { const n: number = x; };
declare const b: P<string | Record<"a" | "b", number>>;
const n2: number = b;
const ok: P<string | { [K in string]: number }> = { x: [1] };
const bad: P<string | { [K in string]: number }> = { x: 1 };
