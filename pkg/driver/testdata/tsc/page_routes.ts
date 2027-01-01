// Linked lists, routes and schemas.
export {};
// linked structures, unions declared above their members, parsers
type Cell<T> = null | {
	head: T;
	tail: Cell<T>;
};
const cons = <T>(head: T, tail: Cell<T>): Cell<T> => ({ head, tail });
function toArray<T>(c: Cell<T>): T[] { const out: T[] = []; for (let p = c; p; p = p.tail)
	out.push(p.head); return out; }
function mapCell<T, U>(c: Cell<T>, f: (t: T) => U): Cell<U> { return c ? { head: f(c.head), tail: mapCell(c.tail, f) } : null; }
function reverse<T>(c: Cell<T>): Cell<T> { let acc: Cell<T> = null; while (c) {
	acc = { head: c.head, tail: acc };
	c = c.tail;
} return acc; }
const cells = cons(1, cons(2, null));
toArray(cells).map(n => n.toFixed());
cells.head;
cells?.tail?.head.toFixed();
mapCell(cells, n => String(n))?.head.length;
toArray(reverse(cells))[0].toUpperCase();
type Route = Leaf | Branch;
interface Leaf {
	type: "leaf";
	path: string;
	handler: (req: Req) => Res;
}
interface Branch {
	type: "branch";
	prefix: string;
	routes: Route[];
}
interface Req {
	url: string;
	params: Record<string, string>;
}
type Res = {
	status: number;
	body?: Body;
};
type Body = string | Body[];
const routes: Route[] = [{ type: "leaf", path: "/", handler: req => ({ status: 200, body: req.url }) }, { type: "branch", prefix: "/api", routes: [{ type: "leaf", path: "/u", handler: ({ params }) => ({ status: 200, body: [params.id, ["x"]] }) }] }];
const broken: Route = { type: "branch", prefix: "/", routes: [{ type: "leaf", path: "/", handler: () => ({ status: "ok" }) }] };
function match(rs: Route[], url: string): Leaf | undefined { for (const r of rs) {
	if (r.type === "leaf") {
		if (r.path === url)
			return r;
	}
	else if (url.startsWith(r.prefix)) {
		const m = match(r.routes, url.slice(r.prefix.length));
		if (m)
			return m;
	}
	r.handler;
} return undefined; }
match(routes, "/api/u")?.handler({ url: "", params: {} }).body?.length;
match(routes, "/").handler;
type Validator<T> = (v: unknown) => v is T;
type Schema = {
	type: "string";
} | {
	type: "number";
	min?: number;
} | {
	type: "array";
	items: Schema;
} | {
	type: "object";
	props: Record<string, Schema>;
	required?: string[];
};
function validate(s: Schema, v: unknown, path: string[] = []): string[] { switch (s.type) {
	case "string": return typeof v === "string" ? [] : [path.join(".") + ": string"];
	case "number": return typeof v === "number" && v >= (s.min ?? -Infinity) ? [] : ["number"];
	case "array": return Array.isArray(v) ? v.flatMap((x, i) => validate(s.items, x, [...path, String(i)])) : ["array"];
	case "object": {
		if (typeof v !== "object" || v === null)
			return ["object"];
		const o = v as Record<string, unknown>;
		return Object.entries(s.props).flatMap(([k, p]) => k in o ? validate(p, o[k], [...path, k]) : s.required?.includes(k) ? [k] : []);
	}
} }
validate({ type: "object", props: { a: { type: "array", items: { type: "number", min: 1 } } } }, {});
validate({ type: "object", props: { a: { type: "array", items: { type: "nope" } } } }, {});
validate({ type: "array", items: { type: "number", min: "1" } }, []);
type Infer<S> = S extends {
	type: "string";
} ? string : S extends {
	type: "number";
} ? number : S extends {
	type: "array";
	items: infer I;
} ? Infer<I>[] : S extends {
	type: "object";
	props: infer P;
} ? {
	[K in keyof P]: Infer<P[K]>;
} : never;
const user = { type: "object", props: { name: { type: "string" }, tags: { type: "array", items: { type: "number" } } } } as const;
type User = Infer<typeof user>;
const u: User = { name: "a", tags: [1] };
u.tags[0].toFixed();
type Listener<E> = ((e: E) => void) | {
	handle(e: E): void;
} | Listener<E>[];
function emit<E>(l: Listener<E>, e: E) { if (typeof l === "function")
	l(e);
else if (Array.isArray(l))
	l.forEach(x => emit(x, e));
else
	l.handle(e); }
emit<number>([n => n.toFixed(), { handle(n) { n.toFixed(); n.foo; } }], 1);
type Fiber = {
	child: Fiber | null;
	sibling: Fiber | null;
	return: Fiber | null;
	tag: number;
};
function visit(f: Fiber) { let node: Fiber | null = f; outer: while (node) {
	if (node.child) {
		node = node.child;
		continue;
	}
	while (node) {
		if (node === f)
			return;
		if (node.sibling) {
			node = node.sibling;
			continue outer;
		}
		node = node.return;
	}
} }
const fib: Fiber = { child: null, sibling: { child: null, sibling: null, return: null, tag: 1 }, return: null, tag: "0" };
type Cmd = [
	name: string,
	...args: Arg[]
];
type Arg = string | number | Cmd;
const run = ([name, ...args]: Cmd): string => `${name}(${args.map(a => Array.isArray(a) ? run(a) : a).join()})`;
run(["a", 1, ["b", "c", ["d"]]]);
run(["a", true]);
run([1]);
