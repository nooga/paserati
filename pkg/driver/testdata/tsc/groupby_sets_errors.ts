// Object.groupBy, set methods, withResolvers and Error causes in ordinary code.
const g = Object.groupBy([1, 2], x => x > 1 ? "a" : "b");
g.a?.length;
g.b?.[0].toFixed();
const s1 = new Set([1]);
const s2 = new Set([2]);
const u: Set<number> = s1.union(s2);
s1.intersection(s2).has(1);
s1.difference(s2).size;
s1.symmetricDifference(s2);
const sb: boolean = s1.isSubsetOf(s2) || s1.isSupersetOf(s2) || s1.isDisjointFrom(s2);
const mix: Set<number | string> = s1.union(new Set(["a"]));
class E1 extends Error {
	constructor(m?: string, o?: ErrorOptions) { super(m, o); }
}
new E1("a", { cause: 1 }).cause;
const eo: ErrorOptions = { cause: "x" };
const mg = Map.groupBy([{ k: "a", v: 1 }], x => x.k);
mg.get("a")?.[0].v.toFixed();
class Ctx {
	private m = new Map<string, unknown>();
	get<T>(k: string): T | undefined { return this.m.get(k) as T | undefined; }
	set<T>(k: string, v: T) { this.m.set(k, v); return this; }
}
new Ctx().set("a", 1).get<number>("a")?.toFixed();
