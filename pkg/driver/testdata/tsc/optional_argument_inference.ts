// undefined passed for an optional parameter.
declare function f<T>(a: T, b?: T): T;
declare const u: number | undefined;
const r1: 0 = f(1, u);
const r2: 0 = f("a", undefined);
const r3: 0 = f(u, 1);
const r4: 0 = f(1, null);
declare function g<T>(b?: T): T;
const r5: 0 = g(u);
const r6: 0 = g(undefined);
const r7: 0 = g<number>(u);
function h<T>(x?: T): T[] { return x === undefined ? [] : [x]; }
const r8: 0 = h(u);
const r9: 0 = h([1].find(x => x > 0));
declare const s: string | null | undefined;
const r10: 0 = h(s);
declare function k<T>(o: {
	a: T;
}, d?: (t: T) => void): T;
const r11: 0 = k({ a: 1 }, undefined);
