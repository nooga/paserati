// What a class owes its base: super() arguments and abstract members.
export {};
class Base { v: number; constructor(n: number) { this.v = n; } }
abstract class Abs { abstract m(): void; }
namespace ns { export class Base { v: number; constructor(n: number) { this.v = n; } } export abstract class Abs { abstract m(): void; } }
class A1 extends ns.Base { constructor() { super("a"); } }
class A2 extends Base { constructor() { super("a"); } }
class A3 extends Base { constructor() { super(); } }
class A4 extends ns.Base { constructor() { super(); } }
class B1 extends ns.Abs {}
class B2 extends Abs {}
abstract class B3 extends ns.Abs {}
class B4 extends B3 {}
class B5 extends ns.Abs { m() {} }
class B6 extends Abs { m() {} }
namespace N { export class Base { constructor(n: number) {} } export abstract class Abs<T> { abstract m(): T; abstract p: number; } }
class C1 extends N.Base { constructor() { super("a"); } }
class C2 extends N.Abs<string> {}
class C3 extends N.Abs<string> { m() { return ""; } p = 1; }
class C4 extends N.Abs<string> { m() { return ""; } }
const o = { Base, inner: { Abs } };
class D1 extends o.Base { constructor() { super("a"); } }
class D2 extends o.inner.Abs {}
new ns.Abs(); new Abs(); new ns.Base("a"); new ns.Base(1);
class E1 extends ns.Base { constructor() { super(1); this.v.nope; } }
const X1 = class extends ns.Abs {}; const X2 = class extends Abs {};
namespace N { export class G<T> { constructor(t: T, o?: number) {} } export class Ov { constructor(a: string); constructor(a: number, b: number); constructor(a: any, b?: any) {} } export class No { } export class Sup extends Base { } }
class F1 extends N.G<string> { constructor() { super(1); } }
class F2 extends N.G<string> { constructor() { super("a", 1); } }
class F3 extends N.Ov { constructor() { super(1, 2); } } class F4 extends N.Ov { constructor() { super("a"); } } class F5 extends N.Ov { constructor() { super(true); } }
class F6 extends N.No { constructor() { super(1); } } class F7 extends N.Sup { constructor() { super(""); } }
class G<T> { constructor(t: T[]) {} } class F8 extends G<number> { constructor() { super(["a"]); } } class F9<U> extends G<U> { constructor(u: U) { super([u]); super(u); } }
import OvD = N.Ov; class H1 extends OvD { constructor() { super(1, 2); } }
abstract class Ac { abstract get g(): number; abstract set g(v: number); abstract readonly r: string; protected abstract h(x: number): void; c() { this.h(1); } abstract [Symbol.iterator](): Iterator<number>; }
class I1 extends Ac {} class I2 extends Ac { g = 1; r = ""; h() {} *[Symbol.iterator]() { yield 1; } } class I3 extends Ac { get g() { return 1; } set g(v) {} constructor(readonly r: string) { super(); } protected h() {} [Symbol.iterator]() { return [1][Symbol.iterator](); } }
interface J1 { m(): void } class J1 extends Abs {} 
abstract class K1 extends Abs { m() {} } class K2 extends K1 {} abstract class K3 extends K1 { abstract m(): void } class K4 extends K3 {}
type Ctor<T = {}> = new (...a: any[]) => T; function Mix<B extends Ctor<Base>>(b: B) { return class extends b { z = 1; }; } class L1 extends Mix(Base) { constructor() { super(1); super("a"); } }
class M1 extends Map<string, number> { constructor() { super([["a", 1]]); } } class M2 extends Error { constructor(m: string) { super(m, { cause: 1 }); } } class M3 extends Array<number> { constructor() { super(3); super(1, 2); } }
class M5 extends Promise<number> { constructor() { super((r) => r(1)); } } class M6 extends Set<string> { constructor(x?: Iterable<string>) { super(x); } } class M7 extends Error { constructor(...a: ConstructorParameters<typeof Error>) { super(...a); } }
class M8 extends Object { constructor() { super(); } } class M9 extends Date { constructor(x: number) { super(x); } } class M10 extends Uint8Array { constructor() { super(4); } } class M11 extends Function { constructor() { super("a", "b"); } }
