// expect: true,true,true,5,true,true
// paserati#757: instanceof and class extends read "prototype" through a Proxy
// of a constructor (its get trap, or the target when there is none), and
// `new Derived(...)` with the implicit constructor reaches the proxy's
// [[Construct]].
class A {
  x: number;
  constructor(x: number) {
    this.x = x;
  }
}
const P: any = new Proxy(A, {});
const F: any = function () {};
const r: any[] = [];
r.push(new A(1) instanceof P);
r.push(new (F as any)() instanceof new Proxy(F, {}));
class C extends (P as typeof A) {}
const c = new C(5);
r.push(c instanceof A);
r.push(c.x);
// A get trap that substitutes the prototype is honoured.
const Q: any = new Proxy(A, {
  get(t: any, k: any) {
    return k === "prototype" ? Object.prototype : t[k];
  },
});
r.push(({}) instanceof Q);
// The derived class itself is still an instance of the proxy and of itself.
r.push(c instanceof P && c instanceof C);
r.join(",");
