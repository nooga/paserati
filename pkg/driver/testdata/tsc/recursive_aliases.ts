// Members of an alias typed by the alias itself are checked and narrowed as what it stands for.
export {};
type Tree = null | {
	left: Tree;
	right?: Tree;
	kids: Tree[];
	up(): Tree;
	value: number;
};
function sum(t: Tree): number { if (!t)
	return 0; return t.value + sum(t.left) + (t.left?.value ?? 0) + (t.right?.value ?? 0); }
function walk(t: NonNullable<Tree>) { t.left.value; t.right.value; t.right?.left?.value.toFixed(); if (t.left) {
	t.left.value;
	t.left.valu;
} t.kids[0]?.value; t.kids.map(k => k?.value); t.up()?.value; for (const k of t.kids) {
	k?.value;
	k.value;
} const { left, right } = t; left?.value; right?.value; left.value; }
type List<T> = {
	head: T;
	tail: List<T>;
} | undefined;
declare let l: List<string>;
while (l) {
	l.head.toUpperCase();
	l = l.tail;
}
type Json = string | number | boolean | null | Json[] | {
	[k: string]: Json;
};
declare const j: Json;
if (typeof j === "object" && j !== null && !Array.isArray(j)) {
	const v = j["a"];
	if (typeof v === "string")
		v.toUpperCase();
	if (typeof v === "number")
		v.toUpperCase();
	v.foo;
	if (Array.isArray(v))
		v.map(x => typeof x === "string" ? x.length : x);
}
type Node1 = {
	next: Node1 | null;
	prev?: Node1;
	v: number;
};
let n: Node1 | null = null! as Node1 | null;
while (n) {
	n.prev?.v;
	n.next.v;
	n = n.next;
}
let cur: Tree = { left: null, kids: [], up: () => null, value: 1 };
let depth = 0;
while (cur) {
	depth++;
	cur = cur.left;
}
cur = { left: { left: null, kids: [], up: () => null, value: "" }, kids: [], up: () => null, value: 1 };
type S = {
	a?: S;
	f: (s: S) => S | undefined;
};
function r(s: S) { s.a?.a?.f(s)?.a; s.a.a; s.f(s).a; s.f({ f: x => x.a }); }
