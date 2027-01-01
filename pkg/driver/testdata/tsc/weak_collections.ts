const m = new WeakMap(); m.set({}, 1); const r: 5 = m.get({});
const m1 = new WeakMap<object, { a: 1 }>(); m1.set(1, { a: 1 }); m1.get({})!.b;
const s = new WeakSet(); s.add({}); s.add(1); s.add(Symbol());
const w = new WeakRef(1); new WeakRef({ a: 1 }).deref()!.b;
const f = new FinalizationRegistry((x: string) => { x.zz; }); f.register({}, 1); f.register({}, "a", {}); f.register(1, "a"); f.unregister({});
class N { #p = new WeakMap<N, number>(); x(n: N) { this.#p.set(n, "x"); this.#p.set(this, 1); } }
const k: WeakKey = 1; const f2 = new FinalizationRegistry(x => { x; }); f2.register({}, 1);
function g<T extends object>(t: T) { new WeakMap<T, 1>().set(t, 1); new WeakRef(t).deref()?.toString(); }
const z = new WeakMap([[{}, 1]]); const z2: 5 = z;
