// Assertions to type parameters.
class Box<T> {
	constructor(public v: T) { }
}
class K<T extends string> {
	constructor(public v: T) { }
}
const k: 0 = new K("a");
const b0: 0 = new Box("a");
class E<T> {
	items: T[] = [];
	constructor(...xs: T[]) { this.items = xs; }
	add(t: T) { return this; }
}
const e1: E<"a" | "b"> = new E("a", "b");
const e2: E<string> = new E();
const e3: {
	q: E<number | string>;
} = { q: new E(1) };
const e4: E<"a"> = new E("b");
const e5: 0 = new E();
class O<T = string> {
	x?: T;
	constructor(o?: {
		x?: T;
	}) { this.x = o?.x; }
}
const o1: O<number> = new O();
const o2: O<"a" | "b"> = new O({ x: "a" });
const o3: O<number> = new O({ x: "a" });
const o4: 0 = new O();
function f(): O<number> { return new O(); }
class H {
	o: O<boolean> = new O();
	p = new O<boolean>();
	constructor() { this.o = new O({ x: true }); }
}
class Cb<T, R> {
	constructor(public f: (t: T) => R, public init?: R) { }
}
const c1: Cb<number, string> = new Cb(x => x.toFixed());
const c2: Cb<number, string> = new Cb(x => x);
const c3: Cb<string, "a" | "b"> = new Cb(x => "a");
const c4: 0 = new Cb((x: number) => "a");
class L<T> {
	next: L<T> | null = null;
	constructor(public v: T, n?: L<T>) { if (n)
		this.next = n; }
}
const l2: L<number>[] = [new L(1), new L(2, new L(3))];
class Ev<M extends Record<string, unknown[]>> {
	constructor(private h: {
		[P in keyof M]?: (...a: M[P]) => void;
	} = {}) { }
}
const ev: Ev<{
	a: [
		number
	];
}> = new Ev();
const ev2: Ev<{
	a: [
		number
	];
}> = new Ev({ a: n => n.toFixed() });
type R = {
	ok: true;
	v: number;
} | {
	ok: false;
};
const r: Box<R> = new Box({ ok: true, v: 1 });
const rs: Box<R>[] = [new Box({ ok: false })];
const q: Box<number> | undefined = new Box(1);
const q2: Box<number> | Box<string> = new Box("a");
const pr: Promise<Box<"a">> = Promise.resolve(new Box("a"));
async function ab(): Promise<Box<"a" | "b">> { return new Box("a"); }
