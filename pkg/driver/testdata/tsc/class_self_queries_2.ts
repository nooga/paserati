// typeof of a generic class's own static members in its declaration.
class G1<T> {
	static readonly kinds = ["p", "q"] as const;
	static dflt = { a: 1 };
	static n(x: number) { return ""; }
	constructor(public v: T, public k: (typeof G1.kinds)[number]) { }
	f(k: (typeof G1.kinds)[number], n: ReturnType<typeof G1.n>) { }
	g: typeof G1.dflt = { a: "" };
}
new G1<number>(1, "r");
new G1(1, "p").f("r", 1);
