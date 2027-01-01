// Literals beside a wider type.
declare const u: number | undefined;
declare const n: number;
declare function f<T>(a: T, b?: T): T;
declare function f2<T>(a: T, b: T): T;
declare function f3<T>(a: T, b: T | undefined): T;
const r0: 0 = f(1, n);
const r1: 0 = f2(1, n);
const r2: 0 = f(1, u);
const r3: 0 = f2(1, u);
const r4: 0 = f3(1, u);
const r5: 0 = f(1, 2);
declare const us: "a" | undefined;
const r6: 0 = f("b", us);
const r7: 0 = f3("b", us);
enum En {
	A,
	B
}
declare const e: En;
declare function cl<T extends string | number>(a: T, b: T, c?: T): T;
const s2: 0 = cl(1, n);
const s3: 0 = cl(1, 2, u);
const s4: 0 = cl("a", "b");
const s5: 0 = cl(n, 1);
cl(1, "a");
f2(1, "a");
f2("a", n);
declare const sn: string | number;
const s6: 0 = f2(1, sn);
const s7: 0 = f2(sn, 1);
declare const nl: string | null;
const s8: 0 = f2(nl, "a");
const s9: 0 = f2("a", nl);
const t1: 0 = f2(null, 1);
const t2: 0 = f2(undefined, n);
const t3: 0 = f2({ a: 1 }, u);
const t4: 0 = f2(true, n > 1);
declare const ar: number[] | undefined;
const t5: 0 = f2([1], ar);
const t6: 0 = f(ar, []);
declare function pk<T, K extends keyof T>(o: T, a: K, b: K): T[K];
declare const k: "x" | "y";
const t7: 0 = pk({ x: 1, y: "a" }, "x", k);
