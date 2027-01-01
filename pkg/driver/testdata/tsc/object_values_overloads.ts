declare function v1<T>(o: { [s: string]: T }): T[];
declare function v2<T>(o: ArrayLike<T>): T[];
declare function v3<T>(o: { [s: string]: T } | ArrayLike<T>): T[];
declare function v4<T>(o: { [s: string]: T } | ArrayLike<T>): T[]; declare function v4(o: {}): any[];
declare function fe1<T = any>(entries: Iterable<readonly [PropertyKey, T]>): { [k: string]: T };
declare function fe2<T>(entries: Iterable<readonly [string, T]>): { [k: string]: T };
declare const x: Record<string, number>; enum E { A, B } enum S { A = "a", B = "b" }
declare const m: Map<string, number>; declare const u: URLSearchParams; declare const e: [string, number][];
const a1: never = v1(x);
const a3: never = v3(x);
const a4: never = v4(x);
const b1: never = v1(E);
const b3: never = v3(E);
const b4: never = v4(E);
const b5: never = v4(S);
const c1: never = fe1(m);
const c2: never = fe2(m);
const c3: never = fe1(u);
const c4: never = fe1(e);
const c5: never = fe1(e.map(([k, v]) => [k, v]));
const c6: never = fe2(e.map(([k, v]) => [k, v]));
const d1: never = v2({ length: 3 });
interface X<T> { concat(...items: (readonly T[])[]): T[]; concat(...items: (T | readonly T[])[]): T[]; }
declare const xn: X<number>;
const f4: never = xn.concat([2]);
const f5: never = xn.concat(2, [3]);
const f6: never = xn.concat("a");
function gen2<T>(t: Record<string, T>, k: { [key: string]: T }) { const g1: never = v1(t); const g2: never = v3(t); const g3: never = v3(k); }
