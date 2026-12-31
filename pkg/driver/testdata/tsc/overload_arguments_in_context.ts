// Arguments that do not fit an overload by themselves are checked with its parameter as context.
declare function o1(a: {
	k: "x";
	xs: [
		number,
		string
	][];
}): 1;
declare function o1(a: {
	k: "y";
	m: Record<string, number[]>;
}): 2;
const a: 1 = o1({ k: "x", xs: [[1, "a"]] });
const b: 2 = o1({ k: "y", m: { a: [] } });
o1({ k: "x", xs: [[1, 2]] });
o1({ k: "z" });
const c = [1, 2].reduce<[
	number,
	number
]>((a, n) => [a[0] + n, a[1]], [0, 0]);
c[1].toFixed();
const d = ["a"].reduce<{
	seen: Set<string>;
	out: string[];
}>((s, x) => ({ ...s, out: [...s.out, x] }), { seen: new Set(), out: [] });
d.out[0].trim();
const e = ["a"].reduce<Record<string, string[]>>((m, x) => { (m[x] ??= []).push(x); return m; }, {});
const f = ["a"].reduce((m, x) => { m[x] = 1; return m; }, {} as Record<string, number>);
const g = [1].reduce<number[][]>((acc, x) => { acc.push([x]); return acc; }, [[]]);
const h = [1].reduce<string>((acc, x) => acc + x, 0);
const [ev, od] = [1, 2].reduce<[
	number[],
	number[]
]>(([e, o], n) => n % 2 ? [e, [...o, n]] : [[...e, n], o], [[], []]);
ev[0].toFixed();
