export {}
interface Option<T> {
	zip1<O extends Array<Option<any>>>(...others: O): Option<[T, ...U1<O>]>;
	val: T;
}
type U<T> = T extends Option<infer V> ? V : never;
type U1<T> = { [k in keyof T]: T[k] extends Option<any> ? U<T[k]> : never };
declare const a: Option<number>; declare const b: Option<string>; declare const c: Option<boolean>;
const z = a.zip1(b, c).zip1(a, b).zip1(c, a, b);
const y: string = z.val;
const x: [[[number, string, boolean], number, string], boolean, number, string] = z.val;
