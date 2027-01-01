// @unused
export class A {
  private _nextId = 0;
  private other = 0;
  get nextId() { return "" + this._nextId++; }
  clone(c: A) { c.other = 1; return c?.other; }
}
export class B<T> {
  private v?: T; private w = new Map<string, B<T>>(); private x = 1; private y = 1; private z = { q: 1 };
  m(o: B<T> | undefined, k: B<string> | A) { o!.v; (o as B<T>).w; o?.x; if (k instanceof B) { k.y; } this.z.q = 1; }
}
export const expr = class { private p = 1; private u = 1; f() { return this.p; } };
export class Base { private b = 1; private c = 1; static s(x: Base) { x.b; } } export class Der extends Base { }
export class Ty { private a: number = 1; private b: number = 1; t!: Ty["a"]; u(): Ty["b"] { return 1; } }
export class Fl { private a = 1; private b = 1; private c = 1; private d = 1; m(self: this) { return self.a; } n() { const s = this; s.b;  const any: any = this; any.d; } }
export class Gen<T extends { q: number }> { private t: T; private f: () => void; constructor(t: T) { this.t = t; this.f = () => { }; } go() { this.f(); } }
export class Narrow { private s: string | null = null; private n?: number; private arr: number[] = []; m() { if (this.s) { this.s.length; } while (this.n !== undefined) { this.n = undefined; } this.arr = []; this.arr.length; } }
export class S1 { private static seq = 0; readonly key = `k-${++S1.seq}`; }
export class S2 { private static seq = 0; readonly key: string = "a" + S2.seq; }
export class S3 { private static seq = 0; private static next() { return S3.seq; } readonly id = S3.next(); static { S3.seq = 1; } }
export class S4 { private static a = 1; static b = S4.a; private static c = 1; static { S4.c; } private static d = 1; static e = () => S4.d; private static f = 1; static g = class { x = S4.f; }; }
export class S5 { private v = 1; static of(c: S5) { return c.v; } static z = new S5().v; private w = 1; static y = ((c: S5) => c.w); }
export class S6 { private w = 1; static y = ((c: S6) => c.w); }
export class S7 { private w = 1; static y = new S7().w; }
export const C8 = class K8 { private static w = 1; static y = K8.w; };
class P { private static q = 1; private static z = 2; } export class S9 extends P { static r = P.q; }
export class S10 { private static inst: S10 | undefined; private n = 1; static get() { return (S10.inst ??= new S10()).n; } private static count = 0; private id = S10.count++; }
export class S11 { private static m = new Map<string, number>(); private k = S11.m.get("a") ?? 0; v() { return this.k; } }
