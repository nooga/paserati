// A method's type parameter that defaults to one of its interface's.
interface Pr<X> { then<R = X, E = never>(f?: ((x: X) => R | Pr<R>) | null): Pr<R | E>; get(): X; same<R = X>(): Pr<R> }
declare const p: Pr<{ a: 1 }>;
const a1: 1 = p.then().get();
const a2: 1 = p.same().get();
const a3: 1 = p.then(null).get();
const a4: 2 = p.then(x => x.a).get();
const ok: { a: 1 } = p.same().same().then().get();

// Reached through an alias that is declared later.
interface Later { opt: Opts; next: Pr<Later>; me(o: Opts): this }
type Opts = Record<string, any>;
declare const l: Pr<Later>;
l.then(x => 5).get().nope;
l.then(x => x.next).then(x => x.nope);
l.then().get().nope;

// Deeper in the result, in a class, and as a constraint.
interface Many<X> { same<R = X>(): R[] }
declare const m: Many<{ a: 1 }>;
const b1: 1 = m.same();
declare class C<X> { same<R = X>(): C<R>; get(): X }
declare const c: C<{ a: 1 }>;
const b2: 1 = c.same().get();
const b3: 1 = c.same().same().get();
interface Bound<X> { same<R extends X>(): R; opt<R = X>(r?: R): Bound<R>; get(): X }
declare const b: Bound<{ a: 1 }>;
const b4: 1 = b.same();
const b5: 1 = b.opt().get();
class K { n = 1; q(): Pr<this> { return null!; } }
class L extends K { m = "" }
new L().q().then().get().m.nope;
new L().q().then(x => x.m).get().nope;
