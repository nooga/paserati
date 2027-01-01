type FA<Arr, Depth extends number> = { done: Arr; recur: Arr extends ReadonlyArray<infer I> ? FA<I, [-1, 0, 1, 2, 3, 4, 5, 6, 7, 8, 9, 10, 11, 12, 13, 14, 15, 16, 17, 18, 19, 20][Depth]> : Arr }[Depth extends -1 ? "done" : "recur"];
interface X<T> {
  flat<A, D extends number = 1>(this: A, depth?: D): FA<A, D>[];
  concat(...items: (readonly T[])[]): T[]; concat(...items: (T | readonly T[])[]): T[];
  flatMap<U, This = undefined>(cb: (this: This, value: T, index: number, array: T[]) => U | ReadonlyArray<U>, thisArg?: This): U[];
}
interface OC {
  values<T>(o: { [s: string]: T } | ArrayLike<T>): T[]; values(o: {}): any[];
  entries<T>(o: { [s: string]: T } | ArrayLike<T>): [string, T][]; entries(o: {}): [string, any][];
  fromEntries<T = any>(entries: Iterable<readonly [PropertyKey, T]>): { [k: string]: T }; fromEntries(entries: Iterable<readonly any[]>): any;
  freeze<T extends Function>(f: T): T;
  freeze<T extends { [idx: string]: U | null | undefined | object }, U extends string | bigint | number | boolean | symbol>(o: T): Readonly<T>;
  freeze<T>(o: T): Readonly<T>;
  assign<T extends {}, U>(target: T, source: U): T & U; assign<T extends {}, U, V>(target: T, s1: U, s2: V): T & U & V; assign(target: object, ...sources: any[]): any;
  defineProperty<T>(o: T, p: PropertyKey, a: PropertyDescriptor & ThisType<any>): T;
  descs<T>(o: T): { [P in keyof T]: TypedPropertyDescriptor<T[P]> } & { [x: string]: PropertyDescriptor };
}
interface AC {
  from<T>(a: ArrayLike<T>): T[]; from<T, U>(a: ArrayLike<T>, f: (v: T, k: number) => U, thisArg?: any): U[];
  from<T>(a: Iterable<T> | ArrayLike<T>): T[]; from<T, U>(a: Iterable<T> | ArrayLike<T>, f: (v: T, k: number) => U, thisArg?: any): U[];
}
declare const O: OC; declare const A: AC; declare const xn: X<number>; declare const xnn: X<number[]>;
const x: Record<string, number> = { a: 1 }; interface I { a: number; b: number } declare const i: I; enum E { A, B }
const a1: never = O.values(x); const a2: never = O.entries(x);
const a3: never = O.values({ a: 1, b: "x" }); const a4: never = O.entries({ a: 1, b: "x" });
const a5: never = O.values(i); const a6: never = O.entries(i); const a7: never = O.values(E); const a8: never = O.values([1, 2]);
const a9: never = O.values("abc");
const b1: never = O.fromEntries([["a", 1]]); const b2: never = O.fromEntries(new Map([["a", 1]])); const b3: never = O.fromEntries(O.entries(x));
const b4: never = O.fromEntries(O.entries(x).map(([k, v]) => [k, v + 1])); const b5: never = O.fromEntries([["a", 1], ["b", "x"]]);
const b6: never = O.fromEntries(new URLSearchParams("a=1")); const b7: Record<string, number> = O.fromEntries(O.entries(x).filter(([k]) => k));
const c1: never = O.freeze({ a: 1, b: [1] }); const c2: never = O.freeze([1, 2]); const c3: never = O.freeze(["a"] as const); const c4: never = O.freeze(() => 1);
const c5: never = O.freeze({ a: "x", b: { c: "y" } }); const c6: never = O.freeze({ a: ["x"] }); const c7: never = O.freeze(new Map<string, number>()); const c8: never = O.freeze(i); const c9: never = O.freeze(["a", "b"]);
const d1: never = O.assign({ a: 1 }, { b: "x" }); const d2: never = O.assign({}, x, { c: true }); const d3: never = O.assign(i, { a: "x" });
const d4: never = O.defineProperty({ a: 1 }, "x", { value: 1 }); const d5: never = O.descs({ a: 1 });
const e1: never = A.from([1, 2]); const e2: never = A.from("abc"); const e3: never = A.from({ length: 3 }); const e4: never = A.from({ length: 3 }, (_, i) => i * 2);
const e5: never = A.from(new Set([1]), v => String(v)); const e6: never = A.from(new Map([["a", 1]])); const e7: never = A.from(new Map([["a", 1]]).values()); const e8: never = A.from([1, 2].entries());
const e9: never = A.from<number>([1]); const e10: never = A.from(new Map([["a", 1]]), ([k, v]) => ({ k, v })); const e11: never = A.from({ length: 2 }, () => [0, 1]); const e12: never = A.from([1, "a"] as const);
const f1: never = xnn.flat(); const f2: never = xn.flat(); const f3: never = xnn.flat(2); const f4: never = xn.concat([2]); const f5: never = xn.concat(2, [3]); const f6: never = xn.concat("a");
const g1: never = xn.flatMap(v => [v, String(v)]); const g2: never = xn.flatMap(v => v); const g3: never = xn.flatMap(v => v > 1 ? [v] : []); const g4: never = xn.flatMap((v, i) => [[v, i]]); const g5: never = xn.flatMap(v => ({ v }));
function gen<T extends object>(t: T) { const g1: never = O.values(t); const g2: never = O.entries(t); const g3: never = O.assign({}, t); const g4: never = O.freeze(t); const g5: never = O.assign(t, { q: 1 }); }
function gen2<T>(t: Record<string, T>, ts: T[][]) { const g1: never = O.values(t); const g2: never = O.entries(t); const g3: never = ts.flat(); const g4: never = A.from(ts); }
