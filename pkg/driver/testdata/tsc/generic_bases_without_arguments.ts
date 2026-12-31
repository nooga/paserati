// A base named without type arguments has its parameters' defaults.
class N { id = 1 }
class C<T extends N = N> extends N {
  nodes: T[] = [];
  constructor(public opts?: { n: T }) { super(); }
  static make(): number { return 1; }
}
class R1 extends C { r = 1; constructor() { super(); } }
class R2 extends C { r = 1; constructor() { super({ n: 5 }); } }
class R3 extends C { r = 1 }
new R3({ n: 5 });
new R3({ n: new N() });
new R3().nodes[0].nope;
R3.make().nope;
new R1().opts!.nope;
const n: N[] = new R2().nodes, s: string[] = new R2().nodes;

// A default has to satisfy its constraint.
class Bad<T extends string = number> { x!: T }
interface BadI<T extends string = number> { x: T }

// Without a default, the arguments are required.
class G<T> { v!: T; constructor(v: T) {} }
class H1 extends G { constructor() { super(1); } }
class H2<T> extends G<T> { constructor(v: T) { super(v); const n: number = this.v; } }
class P<A, B = A> { a!: A; b!: B; constructor(n: number) {} }
class H3 extends P { constructor() { super(1); } }
class H4 extends P<string> { constructor() { super("a"); this.b.nope; } }
