// `this` in an interface is a type parameter bound to whatever a member is
// used on: an interface inheriting it, a type parameter's argument, a whole
// intersection. The object is one, so every use below is also a real read.
// expect: ok

interface Wrap<T> {
  inner: T;
  // The argument is the outer `this`, not Wrap's own.
  wrapped(): Wrap<this>;
}
interface Base<T> {
  value: T;
  same(): this;
  key(): keyof this;
  self: this;
  wrap(): Wrap<this>;
  pair<U>(u: U): [this, U];
  read: { [P in keyof this]: this[P] };
  long: this extends { extra: any } ? "yes" : "no";
}
interface Base<T> {
  merged(): this[]; // a merged declaration shares the same `this`
}
interface Der<T> extends Base<T> {
  extra: string;
}
type Mixed = Base<number> & { zz: string };

const o: any = { value: 1, extra: "x", zz: "z", long: "yes" };
o.same = () => o;
o.key = () => "extra";
o.self = o;
o.read = o;
o.wrap = () => ({ inner: o, wrapped: () => ({ inner: { inner: o } }) });
o.pair = (u: any) => [o, u];
o.merged = () => [o];

const d: Der<number> = o;
const b: Base<number> = o;
const m: Mixed = o;

const a1: string = d.same().extra;
const a2: string = d.self.self.same().extra;
const a3: "value" | "same" | "key" | "self" | "wrap" | "pair" | "read" | "long" | "merged" | "extra" = d.key();
const a4: string = d.wrap().inner.extra;
const a5: string = d.wrap().wrapped().inner.inner.extra;
const a6: [Der<number>, boolean] = d.pair(true);
const a7: string = d.merged()[0].extra;
const a8: string = d.read.extra;
const a9: "yes" = d.long;
const b1: Base<number> = b.same();
const m1: string = m.same().self.zz;

// A type parameter's members have it for `this`, not its constraint.
function keep<T extends Base<number>>(t: T): T {
  const again: T = t.self;
  return again.same();
}
const k1: string = keep(d).extra;

// An interface takes a class's `this` the same way, and an intersection's.
class Node1 {
  next(): this {
    return this;
  }
}
interface Named extends Node1 {
  name: string;
}
type Both = Node1 & { n: number };
interface Two extends Both {
  extra: string;
}
const named: Named = Object.assign(new Node1(), { name: "n" });
const two: Two = Object.assign(new Node1(), { n: 1, extra: "t" });
const n1: string = named.next().name;
const t1: string = two.next().next().extra;

// A class implementing one returns its own `this`.
interface Chain {
  step(): this;
}
class Impl implements Chain {
  count = 0;
  step(): this {
    this.count++;
    return this;
  }
}
const c1: number = new Impl().step().step().count;

[a1, a2, a3, a4, a5, a6[0].extra, a7, a8, a9, b1.value, m1, k1, n1, t1, c1].join() ===
"x,x,extra,x,x,x,x,x,yes,1,z,x,n,t,2"
  ? "ok"
  : "wrong";
