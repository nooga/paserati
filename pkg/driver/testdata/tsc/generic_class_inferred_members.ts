class M<T> { constructor(public v: T) {} get() { return this.v; } arr() { return [this.v]; } opt() { return Math.random() > 0.5 ? this.v : undefined; } async p() { return this.v; } ann(): T { return this.v; } obj() { return { a: this.v }; } prop = [this.v]; get acc() { return this.v; } }
class U extends M<string> { }
const u = new U("a");
const a: null = u.get(); const b: null = u.arr(); const c: null = u.opt(); const d: null = u.p(); const e: null = u.ann(); const f: null = u.obj(); const g: null = u.prop; const h: null = u.acc;
const m = new M(1);
const a1: null = m.get(); const b1: null = m.arr(); const c1: null = m.opt(); const d1: null = m.p(); const e1: null = m.ann(); const f1: null = m.obj(); const g1: null = m.prop; const h1: null = m.acc;
declare const n: M<boolean>;
const a2: null = n.get(); const b2: null = n.arr(); const c2: null = n.opt(); const d2: null = n.p(); const e2: null = n.ann(); const f2: null = n.obj(); const g2: null = n.prop; const h2: null = n.acc;
class N<Q> extends M<Q[]> { } declare const q: N<bigint>;
const a3: null = q.get(); const b3: null = q.arr(); const c3: null = q.opt(); const d3: null = q.p(); const e3: null = q.ann(); const f3: null = q.obj(); const g3: null = q.prop; const h3: null = q.acc;
