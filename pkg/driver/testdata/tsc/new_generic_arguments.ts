// Arguments of a generic class's constructor whose types are known.
type Mode = "a" | "b";
class Q<T> {
	constructor(v: T, modes: Mode[], o?: {
		m: Mode;
		f?: (n: number) => string;
	}, ...rest: number[]) { }
}
new Q(1, ["a"]);
new Q(1, ["a", "b"], { m: "a" });
new Q(1, [], { m: "a", f: n => n.toFixed() });
new Q(1, [], undefined, 1, 2);
new Q("s", ["c"]);
new Q("s", [], { m: "z" });
new Q("s", [], { m: "a", x: 1 });
new Q("s", [], { m: "a", f: n => n });
class C<K, V> {
	m = new Map<K, V>();
	constructor(private load: (k: K) => Promise<V>, private ttl: number, private opts: Partial<{
		max: number;
		on: (e: "hit" | "miss") => void;
	}> = {}) { }
}
const c = new C(async (k: string) => k.length, 100, { on: e => e === "hit" });
const v: string = c;
new C(async (k: string) => k.length, "100");
new C(async (k: string) => k.length, 1, { max: "1" });
function f<U>(u: U, n: U[]) { return new Q(u, ["a"]); }
new Q(1, ["a"] as const);
new Q(1, [..."ab"] as Mode[]);
