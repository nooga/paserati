// Members of a value under satisfies.
type E = {
	t: "n";
	v: number;
} | {
	t: "s";
	w: string;
};
type Of<T extends E["t"]> = Extract<E, {
	t: T;
}>;
type V<R> = {
	[K in E["t"]]: (e: Of<K>) => R;
};
type V2<R> = {
	n: (e: Of<"n">) => R;
};
type V3<R> = {
	[K in "n" | "s"]: (e: K) => R;
};
declare function v1<R>(v: V<R>): R;
declare function v2<R>(v: V2<R>): R;
declare function v3<R>(v: V3<R>): R;
declare const a: V<number>;
declare const b: V2<number>;
declare const c: V3<number>;
const q1: 0 = v1(a);
const q2: 0 = v2(b);
const q3: 0 = v3(c);
type Api = {
	a: {
		m: "G";
		res: (v: unknown) => string;
	};
	b: {
		m: "P";
		req: (v: unknown) => number;
		res: (v: unknown) => number;
	};
};
interface Ep<Rq, Rs> {
	m: "G" | "P";
	req?: (v: unknown) => Rq;
	res: (v: unknown) => Rs;
}
function f<K extends keyof Api>(api: Api, k: K) { const e: Ep<unknown, unknown> = api[k]; const e2: Ep<number, string> = api[k]; const r = api[k].res(1); return r; }
const as = { a: { m: "G", res: (v: unknown) => "x" }, b: { m: "P", req: (v: unknown) => 1, res: (v: unknown) => 2 } } satisfies Record<string, Ep<any, unknown>>;
function g<K extends keyof typeof as>(k: K) { const e: Ep<unknown, unknown> = as[k]; }
