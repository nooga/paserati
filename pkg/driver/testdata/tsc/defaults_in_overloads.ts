// A type parameter without inferences takes its default, computed from what the
// others are inferred as, in overloads too.
interface Srv { srv: 1 } interface Srv2 { srv2: 2 }
type Base = Srv | Srv2;
type Req<S extends Base = Srv> = S extends Srv ? { r1: 1 } : S extends Srv2 ? { r2: 2 } : never;
type Rep<S extends Base = Srv> = S extends Srv ? { p1: 1 } : S extends Srv2 ? { p2: 2 } : never;
interface I<S extends Base = Srv, R extends Req<S> = Req<S>, P extends Rep<S> = Rep<S>> { s: S; r: R; p: P; next(): I<S, R, P> }
interface O<S extends Base> { s?: S; f?: (s: S) => void } interface O2 { http2: true }
declare function f<Server extends Srv2, Request extends Req<Server> = Req<Server>, Reply extends Rep<Server> = Rep<Server>>(o: O<Server> & O2): I<Server, Request, Reply> & PromiseLike<I<Server, Request, Reply>>;
declare function f<Server extends Srv, Request extends Req<Server> = Req<Server>, Reply extends Rep<Server> = Rep<Server>>(o?: O<Server>): I<Server, Request, Reply> & PromiseLike<I<Server, Request, Reply>>;
const c = f(); const z: 1 = c.r; const z1: 1 = c.p; const z2: 1 = c.next().r;
const d = f({}); const w: 1 = d.r; const w1: 1 = d.p;
declare function g<Server extends Srv, Request extends Req<Server> = Req<Server>, Reply extends Rep<Server> = Rep<Server>>(o?: O<Server>): I<Server, Request, Reply>;
const e = g(); const v: 1 = e.r; const v1: 1 = e.p; const h = g({}); const v2: 1 = h.r;
