// Keys that are the keys of another instantiation of the same alias.
type PO<S extends string> = S extends `${string}:${infer P}/${infer R}` ? {
	[K in P | keyof PO<R>]: string;
} : S extends `${string}:${infer P}` ? {
	[K in P]: string;
} : {};
declare function route<S extends string>(s: S, h: (p: PO<S>) => void): void;
route("/u/:id/p/:pid", p => { p.id.trim(); p.pid.trim(); p.nope; });
declare function r2<S extends string>(s: S): PO<S>;
r2("/u/:id/p/:pid").id;
r2("/u/:id/p/:pid").pid;
r2("/a/:b/:c/:d").c;
const all: PO<"/a/:b/:c/:d"> = { b: "", c: "", d: "" };
const less: PO<"/a/:b/:c/:d"> = { b: "", c: "" };
