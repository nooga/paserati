// Trees, JSON and evaluators.
export {};
// JSON, trees and expression evaluators built on recursive aliases
type Json = string | number | boolean | null | Json[] | {
	[key: string]: Json;
};
function stringify(v: Json, indent = 0): string {
	if (v === null)
		return "null";
	if (typeof v === "string")
		return JSON.stringify(v);
	if (typeof v === "number" || typeof v === "boolean")
		return String(v);
	if (Array.isArray(v))
		return "[" + v.map(x => stringify(x, indent + 1)).join(",") + "]";
	return "{" + Object.keys(v).map(k => `${k}:${stringify(v[k], indent + 1)}`).join(",") + "}";
}
const doc: Json = { name: "x", tags: ["a", 1, null, { deep: [true] }], nested: { a: { b: { c: [] } } } };
const bad1: Json = { name: undefined };
const bad2: Json = { f: () => 1 };
const bad3: Json[] = [1, "a", new Date()];
function get(v: Json, ...path: (string | number)[]): Json | undefined {
	let cur: Json | undefined = v;
	for (const p of path) {
		if (cur === null || typeof cur !== "object")
			return undefined;
		if (Array.isArray(cur))
			cur = typeof p === "number" ? cur[p] : undefined;
		else
			cur = cur[p];
		if (cur === undefined)
			return undefined;
	}
	return cur;
}
const got = get(doc, "nested", "a");
if (typeof got === "string")
	got.toUpperCase();
got.toString();
type Expr = {
	kind: "num";
	value: number;
} | {
	kind: "add" | "mul";
	left: Expr;
	right: Expr;
} | {
	kind: "neg";
	operand: Expr;
} | {
	kind: "call";
	fn: string;
	args: Expr[];
};
const env: Record<string, (...xs: number[]) => number> = { max: Math.max, sum: (...xs) => xs.reduce((a, b) => a + b, 0) };
function evaluate(e: Expr): number {
	switch (e.kind) {
		case "num": return e.value;
		case "add": return evaluate(e.left) + evaluate(e.right);
		case "mul": return evaluate(e.left) * evaluate(e.right);
		case "neg": return -evaluate(e.operand);
		case "call": return env[e.fn](...e.args.map(evaluate));
	}
}
evaluate({ kind: "add", left: { kind: "num", value: 1 }, right: { kind: "neg", operand: { kind: "num", value: 2 } } });
evaluate({ kind: "add", left: { kind: "num", value: "1" }, right: { kind: "num", value: 2 } });
evaluate({ kind: "neg", operand: { kind: "nmu", value: 2 } });
evaluate({ kind: "call", fn: "max", args: [{ kind: "num", value: 1 }, { kind: "neg" }] });
function simplify(e: Expr): Expr {
	if (e.kind === "add" || e.kind === "mul") {
		const left = simplify(e.left), right = simplify(e.right);
		if (left.kind === "num" && right.kind === "num")
			return { kind: "num", value: e.kind === "add" ? left.value + right.value : left.value * right.value };
		return { ...e, left, right };
	}
	if (e.kind === "call")
		return { ...e, args: e.args.map(simplify) };
	return e;
}
const depth = (e: Expr): number => e.kind === "num" ? 1 : e.kind === "call" ? 1 + Math.max(0, ...e.args.map(depth)) : e.kind === "neg" ? 1 + depth(e.operand) : 1 + Math.max(depth(e.left), depth(e.right));
type Tree<T> = {
	value: T;
	left?: Tree<T>;
	right?: Tree<T>;
};
function insert<T>(t: Tree<T> | undefined, value: T, cmp: (a: T, b: T) => number): Tree<T> {
	if (!t)
		return { value };
	return cmp(value, t.value) < 0 ? { ...t, left: insert(t.left, value, cmp) } : { ...t, right: insert(t.right, value, cmp) };
}
function* inorder<T>(t?: Tree<T>): Generator<T> { if (t) {
	yield* inorder(t.left);
	yield t.value;
	yield* inorder(t.right);
} }
let root: Tree<number> | undefined;
for (const n of [3, 1, 2])
	root = insert(root, n, (a, b) => a - b);
for (const v of inorder(root))
	v.toFixed();
type Nested = (string | Nested)[];
const flat = (n: Nested): string[] => n.flatMap(x => typeof x === "string" ? [x] : flat(x));
flat(["a", ["b", ["c"]]]);
flat(["a", [1]]);
type DeepReadonly<T> = T extends (infer U)[] ? readonly DeepReadonly<U>[] : T extends object ? {
	readonly [K in keyof T]: DeepReadonly<T[K]>;
} : T;
const ro: DeepReadonly<{
	a: {
		b: number[];
	};
}> = { a: { b: [1] } };
ro.a.b.push(2);
ro.a.b[0].toFixed();
ro.a = ro.a;
type Menu = {
	label: string;
	items?: Menu[];
	parent?: Menu | null;
};
const menu: Menu = { label: "File", items: [{ label: "Open", items: [] }, { label: "Save" }] };
const find = (m: Menu, l: string): Menu | undefined => m.label === l ? m : m.items?.map(i => find(i, l)).find(Boolean);
find(menu, "Open")?.items?.[0].label;
menu.parent?.parent?.label.trim();
menu.parent.label;
menu.items[0];
