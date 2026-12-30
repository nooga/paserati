// expect: 1,a,2
// An array literal may be of `{}` or `object` as well as of the array member
// of a union: its elements then need not fit that member.
const a: {} | string[] = [1];
const b: object | string[] = [1, true];
interface Item { type: any }
type Node = string | number | Item | Node[];
const c: { children?: Node } = { children: ["a", 1] };
const d: {} | string[] = [...[1, 2]];
[(a as number[])[0], (c.children as Node[])[0], (d as number[]).length].join(",");
