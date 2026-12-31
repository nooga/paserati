// Types computed from a type parameter that are always strings have the members of string.
type P1<T> = T extends object ? {
	[K in keyof T & string]: K | `${K}.${P1<T[K]>}`;
}[keyof T & string] : never;
function a<T extends object>(o: T, p: P1<T>) { p.split(".").reduce<any>((a, k) => a?.[k], o); p.length.toFixed(); }
const b = <T extends object>(o: T, p: P1<T>) => p.split(".").reduce<any>((a, k) => a?.[k], o);
const b2 = <T,>(p: P1<T>): string => p;
const b3 = <T,>(p: P1<T>): number => p;
function c<T>(p: T extends string ? "a" : "b") { p.split("").reduce<any>((a, k) => k, 0); }
function d<T>(p: keyof T & string) { p.split("").map<number>(x => x.length); }
