// Mapped rest parameters, inferred element by element.
type P<T> = (s: string) => T;
declare const num: P<number>;
declare const lit: <S extends string>(s: S) => P<S>;
declare function sq1<T extends unknown[]>(ps: {
	[K in keyof T]: P<T[K]>;
}): T;
declare function sq3<T extends unknown[]>(...ps: {
	[K in keyof T]: P<T[K]>;
}): T;
declare function unb<T extends unknown[]>(...bs: {
	[K in keyof T]: {
		b: T[K];
	};
}): T;
declare function ob<T>(o: {
	[K in keyof T]: P<T[K]>;
}): T;
declare function ob2<T extends object>(o: {
	[K in keyof T]: P<T[K]>;
}): T;
declare const la: {
	b: "a";
};
const z1: [
	0
] = sq1([lit("a")]);
const z2: [
	0
] = sq3(lit("a"));
const z3: [
	0
] = unb(la);
const z4: 0 = ob({ a: lit("a"), b: num });
const z5: 0 = ob2({ a: lit("a") });
const z6: [
	0
] = unb({ b: "a" });
const q = lit("a");
const z7: [
	0
] = sq3(q);
