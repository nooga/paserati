// Type arguments inferred from functions with rest parameters.
export {};
declare function cu<A, B, C>(f: (a: A, b: B) => C): (a: A) => (b: B) => C;
const a: 0 = cu(Math.max);
const b: 0 = cu((...xs: string[]) => xs.length);
const c: 0 = cu((x: number, ...xs: string[]) => xs.length);
declare function un<A, R>(f: (a: A) => R): A;
const d: 0 = un(Math.min);
const e: 0 = un((...a: [
	x: 1,
	y?: 2
]) => a);
const g: 0 = [[1, 2]].map((p) => Math.max(...p));
const h = cu(Math.hypot)(1)(2).toFixed();
const i: 0 = un(String.fromCharCode);
declare function sp<A extends unknown[], R>(f: (...a: A) => R): A;
const j: 0 = sp(Math.max);
type L<A extends unknown[]> = (...args: A) => void;
interface Ev {
	err: [
		Error
	];
	d: [
		c: string,
		n: number
	];
	o: [
	];
	q: [
		x?: number
	];
}
declare class Em<E extends {
	[K in keyof E]: unknown[];
}> {
	on<K extends keyof E>(k: K, f: L<E[K]>): void;
}
const em = new Em<Ev>();
em.on("err", (e) => { const z: 0 = e; });
em.on("d", (c, n) => { const z: 0 = c; const y: 0 = n; });
em.on("o", () => { });
em.on("o", (x) => { });
em.on("q", (x) => { const z: 0 = x; });
em.on("d", (c) => c.nope);
[1].forEach((x) => x.nope);
[1].forEach((x) => { x.nope; });
new Promise<number>((r) => r(1)).then((v) => v.nope);
