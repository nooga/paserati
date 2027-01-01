// typeof of a class's own static members in its declaration.
export {};
class HE extends Error {
	static readonly codes = { 404: "nf", 500: "se" } as const;
	constructor(readonly status: keyof typeof HE.codes) { super(HE.codes[status]); }
}
new HE(404).status;
new HE(400);
class C2 {
	static readonly names = ["a", "b"] as const;
	static inst?: C2;
	name: (typeof C2.names)[number] = "a";
	f(x: typeof C2.names[number]): keyof typeof C2.cfg { return "k"; }
	static cfg = { k: 1 };
}
new C2().f("a");
new C2().f("c");
new C2().name = "z";
class C3 {
	static parse(s: string) { return 1; }
	p: ReturnType<typeof C3.parse> = 2;
	q: Parameters<typeof C3.parse>[0] = 3;
}
class E1 {
	constructor(readonly s: keyof typeof E2.codes, public t: typeof E2.codes[404] = "nf") { }
	f(x: (typeof E2)["codes"]) { return x[404].length; }
}
class E2 {
	static codes = { 404: "nf", 500: "x" } as const;
}
new E1(404).f(E2.codes);
new E1(3);
class G1<T> {
	static readonly kinds = ["p", "q"] as const;
	static dflt = { a: 1 };
	constructor(public v: T, public k: (typeof G1.kinds)[number], o: Partial<typeof G1.dflt> = {}) { }
}
new G1(1, "p", { a: 2 });
new G1(1, "r");
new G1(1, "p", { a: "" });
class B1 {
	static opts = { x: 1 };
}
class B2 extends B1 {
	m(o: typeof B2.opts) { return o.x.toFixed(); }
	static make = (n: number) => n;
	r: ReturnType<typeof B2.make> = 1;
}
new B2().m({ x: 1 });
new B2().m({ x: "" });
