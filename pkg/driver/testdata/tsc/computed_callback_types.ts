// A callback parameter whose type is a conditional over a type parameter that
// has a default.
type Async = (...a: any) => Promise<any>;
interface H<L> { (r: { u: string; l: L }, done: () => void): void } interface AH<L> { (r: { u: string; l: L }): Promise<unknown> }
interface I<L> { on<C = 1, F extends H<L> | AH<L> = H<L>>(n: "a", h: F extends unknown ? F extends Async ? AH<L> : H<L> : F): I<L>; on<F extends (x: number) => void = (x: number) => void>(n: "b", h: F extends unknown ? F : F): void }
declare const i: I<2>;
i.on("a", async (r) => { const n: 1 = r; r.nope; });
i.on("a", (r, done) => { const n: 1 = r.l; const m: 1 = done; done(); });
i.on("a", (r, done, x) => {});
i.on("b", (x) => { const n: 1 = x; });
i.on("b", (x) => x.nope).nope;
i.on("a", 5);
