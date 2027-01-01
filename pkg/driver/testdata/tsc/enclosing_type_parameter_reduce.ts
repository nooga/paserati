// reduce over T[], more.
type R<T> = {
	ok: true;
	value: T;
} | {
	ok: false;
};
type P<T> = (s: string) => R<T>;
declare const num: P<number>;
declare const str: P<string>;
declare const lit: <S extends string>(s: S) => P<S>;
declare const seq: <T extends readonly unknown[]>(...ps: {
	[K in keyof T]: P<T[K]>;
}) => P<T>;
declare const sq2: <T extends readonly unknown[]>(ps: [
	...{
		[K in keyof T]: P<T[K]>;
	}
]) => P<T>;
declare function sq3<T extends unknown[]>(...ps: {
	[K in keyof T]: P<T[K]>;
}): T;
const z1: 0 = seq(num, str);
const z2: 0 = seq(num, lit(","), num);
const z3: 0 = sq2([num, lit(",")]);
const z4: 0 = sq3(num, lit("a"));
const z5: 0 = sq3();
const z6: 0 = sq3((s: string): R<number> => ({ ok: true, value: 1 }));
const r = seq(num, lit(","))("");
if (r.ok) {
	r.value[0].toFixed();
	const c: "," = r.value[1];
	r.value[0].nope;
}
declare function all<T extends readonly unknown[]>(...ps: {
	[K in keyof T]: Promise<T[K]>;
}): Promise<T>;
declare function box<T>(x: T): {
	b: T;
};
declare function unb<T extends unknown[]>(...bs: {
	[K in keyof T]: {
		b: T[K];
	};
}): T;
const y1: 0 = all(Promise.resolve(1), Promise.resolve("a"));
const y2: 0 = unb(box(1), box("a"));
const y3: 0 = unb({ b: 1 }, { b: "x" });
declare function lb<S extends string>(s: S): {
	b: S;
};
const y4: 0 = unb(lb("a"), lb("b"));
