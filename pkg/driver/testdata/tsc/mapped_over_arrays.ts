// A homomorphic mapped type in a call's result over arrays and tuples.
declare function allv<T extends readonly unknown[]>(v: T): { [K in keyof T]: [T[K]] };
declare function allu<T extends unknown[]>(v: T): { [K in keyof T]: [T[K]] };
declare function alln<T>(v: T): { [K in keyof T]: [T[K]] };
declare const tup: readonly [1, "a"];
declare const mtup: [1, "a"];
declare const arr: string[];
declare const rarr: readonly string[];
const n1: number = allv(tup);
const n2: number = allv(mtup);
const n3: number = allv(arr);
const n4: number = allv(rarr);
const n5: number = allu(mtup);
const n6: number = alln(tup);
const n7: number = alln(arr);
