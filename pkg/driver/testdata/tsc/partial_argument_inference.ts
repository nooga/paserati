// A partial object does not decide T when another argument gives it.
export {};
type DP<T> = T extends object ? {
	[K in keyof T]?: DP<T[K]>;
} : T;
declare function m1<T extends object>(base: T, ...over: DP<T>[]): T;
declare function m2<T extends object>(base: T, over: Partial<T>): T;
declare function m3<T extends object>(base: T, over: DP<T>): T;
declare function m4<T extends object>(over: DP<T>, base: T): T;
declare function m5<T extends object>(over: Partial<T>): T;
m1({ a: 1, b: { c: 2, d: "" } }, { b: { c: 3 } }).b.d.trim();
m2({ a: 1, b: "" }, { a: 2 }).b.trim();
m3({ a: 1, b: { c: 2, d: "" } }, { b: { c: 3 } }).b.d.trim();
m4({ b: { c: 3 } }, { a: 1, b: { c: 2, d: "" } }).b.d.trim();
m5({ a: 1 }).a.toFixed();
m1({ a: 1 }, { a: "x" });
m2({ a: 1 }, { a: "x" });
m3({ a: 1 }, { c: 1 });
