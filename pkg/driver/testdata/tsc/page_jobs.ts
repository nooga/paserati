// Enums, namespaces and local types.
export {};
// namespaces, enums compared with strings, local types
enum Status {
	Idle = "idle",
	Busy = "busy",
	Done = "done"
}
interface Idle {
	status: Status.Idle;
}
interface Busy {
	status: Status.Busy;
	progress: number;
}
interface Done {
	status: Status.Done;
	result: string;
}
type Job = Idle | Busy | Done;
function describe(j: Job): string {
	if (j.status === "busy")
		return j.progress.toFixed(1);
	if (j.status === "done")
		return j.result.trim();
	return j.status;
}
function fromString(s: string): Status { const found = Object.values(Status).find(v => v === s); return found ?? Status.Idle; }
const s1: Status = "idle";
const s2: string = Status.Idle;
if (fromString("x") === "nope") { }
namespace Geometry {
	export type Shape = Circle | Rect | Group;
	export interface Circle {
		kind: "circle";
		r: number;
	}
	export interface Rect {
		kind: "rect";
		w: number;
		h: number;
	}
	export interface Group {
		kind: "group";
		shapes: Shape[];
	}
	let cache: Map<Shape, number> | null = null;
	export function area(s: Shape): number { cache ??= new Map(); const hit = cache.get(s); if (hit !== undefined)
		return hit; const a = compute(s); cache.set(s, a); return a; }
	function compute(s: Shape): number { switch (s.kind) {
		case "circle": return Math.PI * s.r ** 2;
		case "rect": return s.w * s.h;
		case "group": return s.shapes.reduce((n, x) => n + area(x), 0);
	} }
	export const unit: Shape = { kind: "rect", w: 1, h: 1 };
	unit.w.toFixed();
	unit.r;
	export let last: Shape | undefined;
	last = unit;
	last.kind;
	last = undefined;
	last.kind;
	export namespace Units {
		export type Len = {
			v: number;
			u: Unit;
		};
		export type Unit = "mm" | "cm";
		export const mm = (v: number): Len => ({ v, u: "mm" });
		export const bad: Len = { v: 1, u: "km" };
	}
}
Geometry.area({ kind: "group", shapes: [{ kind: "circle", r: 1 }, Geometry.unit] });
Geometry.area({ kind: "group", shapes: [{ kind: "circle" }] });
Geometry.Units.mm(2).u.length;
Geometry.Units.mm("2");
Geometry.last.kind;
function parse(src: string) {
	type Result = Ok | Err;
	interface Ok {
		ok: true;
		tokens: Token[];
	}
	interface Err {
		ok: false;
		at: number;
	}
	type Token = {
		type: TokenType;
		text: string;
	};
	enum TokenType {
		Word,
		Num
	}
	const tokens: Token[] = [];
	let i = 0;
	const fail = (at: number): Result => ({ ok: false, at });
	while (i < src.length) {
		const c = src[i];
		if (/\d/.test(c))
			tokens.push({ type: TokenType.Num, text: c });
		else if (/\w/.test(c))
			tokens.push({ type: TokenType.Word, text: c });
		else if (c !== " ")
			return fail(i);
		i++;
	}
	tokens.push({ type: "Word", text: 1 });
	const done: Result = { ok: true, tokens };
	return done as Result;
}
const r = parse("a 1");
if (r.ok)
	r.tokens.map(t => t.text.length);
else
	r.at.toFixed();
r.tokens;
class Graph {
	private readonly nodes = new Map<string, Graph.Node>();
	add(id: string): Graph.Node { const n: Graph.Node = { id, edges: [] }; this.nodes.set(id, n); return n; }
	link(a: string, b: string) { const x = this.nodes.get(a), y = this.nodes.get(b); if (!x || !y)
		throw new Error("missing"); x.edges.push({ to: y, weight: 1 }); x.edges.push({ to: a, weight: 1 }); }
	walk(id: string, seen = new Set<string>()): string[] { const n = this.nodes.get(id); if (!n || seen.has(id))
		return []; seen.add(id); return [id, ...n.edges.flatMap(e => this.walk(e.to.id, seen))]; }
}
namespace Graph {
	export type Node = {
		id: string;
		edges: Edge[];
	};
	export interface Edge {
		to: Node;
		weight: number;
	}
}
const g = new Graph();
g.add("a").edges[0].to.edges[0].weight.toFixed();
g.walk("a").join();
namespace App {
	export const config = { port: 80, host: "h" as string | undefined };
	if (config.host)
		config.host.length;
	config.host.length;
	const list: (string | number)[] = [];
	list.push(1, "a");
	for (const x of list)
		if (typeof x === "string")
			x.length;
		else
			x.toFixed();
	export function start(cb?: (e: Error | null) => void) { cb?.(null); cb(null); return list.length; }
	try {
		start();
	}
	catch (e) {
		if (e instanceof Error)
			e.message;
	}
	const { port, host: h = "d" } = config;
	port.toFixed();
	h.length;
}
App.start(e => e?.message);
App.config.port = "1";
App.list;
