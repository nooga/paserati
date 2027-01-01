interface S { id: string; n: number } declare const d: { s: S[] } | undefined;
const m2 = new Map(d?.s.map((s) => [s.id, s]));
const n1 = new Map<object, string>(Object.entries({ a: Array, b: Map }).map(([n, c]) => [c.prototype, n]));
const n2 = new Map<string, string>(Object.entries({ a: Array, b: Map }).map(([n, c]) => [n, n]));
const n3 = new Map<object, string>([["a", Array]].map(([n, c]) => [[1], "n"]));
type Line = [string] | [string, string]; declare const ls: Line[]; const c1 = ls.concat(d ? [] : [["There"]]);
const c2 = ls.concat([["There"]]); const c3 = ls.concat(d ? [["x", "y"] as Line] : []); const c4 = ls.concat(["a"]); const c5 = ls.concat(d ? [] : [["a", "b"]]); const c6 = ls.concat([["a", "b"], ["c"]]); const c7 = ls.concat(["a", "b"], [["a"]]);
