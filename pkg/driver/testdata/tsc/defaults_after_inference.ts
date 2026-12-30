// Defaults of a method's type parameters that name the interface's.
interface Srv { srv: 1 } interface Prov { p: unknown } interface ProvD extends Prov {}
interface Inst<S extends Srv = Srv, L = 1, P extends Prov = ProvD> { s: S; next(): Inst<S, L, P>; withP<Q extends Prov>(): Inst<S, L, Q>; dflt<Q extends Prov = P>(): Inst<S, L, Q>; wl<M>(m: M): Inst<S, M, P> }
declare function f<Server extends Srv, L = 1, P extends Prov = ProvD>(o?: { s?: Server }): Inst<Server, L, P> & PromiseLike<Inst<Server, L, P>>;
const a = f(); const t1: 1 = a.next(); const t2: 1 = a.withP(); const t3: 1 = a.withP<{ p: 1 }>(); const t4: 1 = a.dflt(); const t5: 1 = a.wl("a"); const t6: 1 = a.withP().s; const t7: 1 = a.dflt().s;
