// Classes with several constructors.
class P {
	x = 0;
	constructor(s: string);
	constructor(x: number, y: number);
	constructor(a: string | number, b?: number) { }
}
new P("a");
new P(1, 2);
new P(1);
new P(true);
new P(1, "a");
const p: 0 = new P("a");
new P();
class G<T> {
	v?: T;
	constructor(v: T);
	constructor(k: string, f: () => T);
	constructor(a: unknown, f?: unknown) { }
}
const g1: 0 = new G(1);
const g2: 0 = new G("a", () => 1);
const g3: G<string> = new G<string>("a");
new G<string>(1);
const g4: G<"a" | "b"> = new G("a");
const g5: 0 = new G<number>("k", () => 2);
new G(1, () => 2);
class Q extends P {
	constructor() { super("a"); }
}
class Q2 extends P {
}
new Q2(1, 2);
new Q2(true);
class G2<T> extends G<T[]> {
}
const g6: 0 = new G2([1]);
class Z {
	static make() { return new Z("a"); }
	private constructor(s: string);
	private constructor(n: number, m: number);
	private constructor(a: unknown, b?: unknown) { }
}
new Z("a");
Z.make();
class Y {
	constructor(f: (x: number) => void);
	constructor(o: {
		on: (e: string) => void;
	}, z?: number);
	constructor(a: unknown) { }
}
new Y(x => x.toFixed());
new Y({ on: e => e.trim() });
new Y(x => x.trim());
