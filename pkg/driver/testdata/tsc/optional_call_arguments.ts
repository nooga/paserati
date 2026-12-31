// What follows `x?.` runs only when x is present.
function s1(signal?: AbortSignal) { signal?.addEventListener("abort", () => { signal.reason; signal.aborted; }); signal?.throwIfAborted(); }
declare const o: {
	on(f: () => void): void;
	v: number;
} | undefined;
o?.on(() => { o.v.toFixed(); });
o?.on(() => o.v);
let p = o;
p?.on(() => p.v);
function s2(x?: {
	f(n: number): void;
	n: number;
}) { x?.f(x.n); x?.f((() => x.n)()); }
