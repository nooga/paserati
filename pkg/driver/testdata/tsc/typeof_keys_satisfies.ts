// Dispatch over the keys of a constant checked with satisfies.
export {};
const h1 = { "u.c": (p: {
		id: number;
	}) => p.id, "u.d": (p: {
		id: number;
		r: string;
	}) => p.r } satisfies Record<string, (p: any) => unknown>;
type H1 = typeof h1;
function d1<K extends keyof H1>(k: K, p: Parameters<H1[K]>[0]): ReturnType<H1[K]> { return (h1[k] as any)(p); }
d1("u.c", { id: 1 }).toFixed();
const h2 = { a: 1, b: "" } satisfies Record<string, unknown>;
type H2 = typeof h2;
declare function d2<K extends keyof H2>(k: K): H2[K];
d2("a").toFixed();
d2("c");
const h3 = { a: 1, b: "" };
type H3 = typeof h3;
declare function d3<K extends keyof H3>(k: K): H3[K];
d3("a").toFixed();
const h4 = { a: (x: number) => x };
type H4 = typeof h4;
function d4<K extends keyof H4>(k: K): H4[K] { return h4[k]; }
d4("a")(1).toFixed();
const h5 = { a: (x: number) => x } satisfies Record<string, (p: any) => unknown>;
type H5 = typeof h5;
function d5<K extends keyof H5>(k: K): H5[K] { return h5[k]; }
d5("a")(1).toFixed();
