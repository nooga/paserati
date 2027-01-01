// Spreads in asserted arrays.
type Mode = "a" | "b";
const m1: Mode[] = ["a"] as const;
const m2: string[] = ["a", "b"] as const;
const m3: readonly string[] = ["a"] as const;
declare function f(m: Mode[]): void;
f(["a"] as const);
f(["c"] as const);
declare function g<T>(m: T[]): T;
const r = g(["a", "b"] as const);
const r1: 0 = r;
const o: {
	m: Mode[];
} = { m: ["a"] } as const;
const o2: {
	m: string[];
} = { m: ["a"] as const };
const w = ["a"] as const;
const m4: Mode[] = w;
const s1 = [..."ab"] as Mode[];
const s2 = [...Object.keys({})] as Mode[];
const s3 = [1, ..."ab"] as Mode[];
const s4 = [1] as Mode[];
const s5 = [...[1]] as Mode[];
const s6 = { a: [..."ab"] } as {
	a: Mode[];
};
class X<T> {
	constructor(v: T, k: Mode[]) { }
}
new X(1, [..."ab"] as Mode[]);
new X(1, ["a"] as const);
