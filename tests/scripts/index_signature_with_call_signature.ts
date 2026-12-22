// expect: 1,2,ab
// A type literal with one call signature keeps its index signatures, a string
// signature covers number keys, and a `var` loop variable has the type of what
// the loop assigns it.
type Table = { [key: string]: number; (): number };
const t = (() => 1) as Table;
t["b"] = 2;
const byNumber: { [key: string]: number } = { 0: 2 };
const n: number = byNumber[+"0"];
let keys = "";
for (var ch of ["a", "b"]) keys += ch.toLowerCase();
[t(), n, keys].join(",");
