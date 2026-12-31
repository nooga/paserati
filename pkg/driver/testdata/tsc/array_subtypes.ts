// Interfaces and classes that extend Array: they are arrays, and have elements.
namespace N1 {
	interface MA extends Array<string> {
		index?: number;
		input?: string;
		0: string;
		groups?: {
			[key: string]: string;
		};
	}
	declare const m: MA | null;
	if (m) {
		m[0].trim();
		m[1].trim();
		m.index?.toFixed();
		const [, a, b] = m;
		a.trim();
		b.trim();
		m.map(x => x.length);
		m.slice(1)[0].trim();
		for (const x of m)
			x.trim();
		m.length.toFixed();
		const { index = 0, groups } = m;
		index.toFixed();
		groups?.a.trim();
		const [w, ...r] = m;
		r.map(x => x.trim());
		const s: string[] = m;
		const q: readonly string[] = m;
		const z: null = m;
		[...m].map(x => x.trim());
		fn(...m);
		m.groups!.y.trim();
		const { y } = m.groups!;
		y.trim();
		Array.from(m)[0].trim();
		(m as string[]).push("a");
		const [k, l] = m.slice(1).map(Number);
		k.toFixed();
		m.push("a");
		m.foo;
		m.at(1)?.trim();
		m.filter(Boolean).join();
		m.entries();
		Array.isArray(m) && m.length;
	}
	declare function fn(...a: string[]): void;
	const first = m?.[1] ?? "a";
	first.trim();
	const t = (m || [])[1];
	t.trim();
	const tt = (m ?? []).map(x => x.trim());
	const c: string[] = m || [];
	const d = m ? m[1] : null;
	d?.trim();
	let e = m![0];
	e = "a";
}
namespace N2 {
	class Stack extends Array<number> {
		peek() { return this[this.length - 1]; }
	}
	interface RO extends ReadonlyArray<string> {
		tag: string;
	}
	interface MA2 extends Array<string> {
		k: number;
	}
	interface MB extends MA2 {
		j: number;
	}
	declare const s: Stack;
	declare const r: RO;
	declare const b: MB;
	declare function last<T>(a: T[]): T;
	declare function lastR<T>(a: readonly T[]): T;
	declare function it<T>(a: Iterable<T>): T;
	declare function al<T>(a: ArrayLike<T>): T;
	declare function rest<T>(...a: T[]): T;
	const a: number[] = s;
	const c: readonly string[] = r;
	const d: string[] = b;
	const f: string[] = s;
	const g: null = s;
	const h: null = b;
	last(s).toFixed();
	last(b).trim();
	lastR(r).trim();
	it(b).trim();
	al(b).trim();
	rest(...b).trim();
	[].concat;
	["a"].concat(b);
	Object.keys(b);
	[...s, ...b];
	const p: (string | number)[] = [...s, ...b];
	new Set(b).has("a");
	Promise.all(s).then(x => x[0].toFixed());
	const u: unknown[] = b;
	const w: object = b;
	const v: {
		length: number;
	} = b;
	function isA(x: string | MB) { if (Array.isArray(x))
		x.k;
	else
		x.trim(); }
}
namespace N3 {
	class Stack<T> extends Array<T> {
		peek(): T | undefined { return this[this.length - 1]; }
		first() { return this[0]; }
		static make<U>(...x: U[]) { const s = new Stack<U>(); s.push(...x); return s; }
	}
	const s = new Stack<number>();
	s.push(1);
	s.push("a");
	s.peek()?.toFixed();
	s.first().toFixed();
	s[0].toFixed();
	s.length.toFixed();
	s.map(x => x + 1).map(x => x.toFixed());
	s.nope;
	for (const x of s)
		x.toFixed();
	const [a] = s;
	a.toFixed();
	s.forEach(x => x.toFixed());
	[...s][0].toFixed();
	class Coll extends Array {
		x = 1;
	}
	const c = new Coll();
	c.push(1, "a");
	c[0].foo;
	c.x.toFixed();
	class Sized extends Array<string> {
		constructor(n: number) { super(n); this.fill(""); Object.setPrototypeOf(this, Sized.prototype); }
		sum() { return this.reduce((a, b) => a + b.length, 0); }
		get last() { return this.at(-1); }
		override push(...items: string[]) { return super.push(...items.map(x => x.trim())); }
	}
	const z: null = new Sized(3).sum();
	const y: null = new Sized(2).last;
	new Sized("a");
	class P2 extends Array<{
		x: number;
	}> {
		constructor(...items: {
			x: number;
		}[]) { super(...items); }
		total() { let t = 0; for (const { x } of this)
			t += x; return t; }
	}
	new P2({ x: 1 }).total().toFixed();
	const q: {
		x: number;
	}[] = new P2();
	const w: string[] = new P2();
	(new P2()).sort((a, b) => a.x - b.x);
	JSON.stringify(new P2());
	Array.isArray(s);
	s instanceof Array;
	const e: null = s.filter(x => x > 1);
	const cc = s.concat([1]);
	cc[0].toFixed();
}
namespace N4 {
	class Stack extends Array<number> {
		peek() { return 1; }
	}
	function a(x: string | [
		number,
		string
	]) { if (Array.isArray(x)) {
		const n: null = x;
	}
	else {
		const m: null = x;
	} }
	function b(x: string | readonly number[]) { if (Array.isArray(x)) {
		const n: null = x;
	}
	else {
		const m: null = x;
	} }
	function c(x: string | Stack) { if (Array.isArray(x)) {
		const n: null = x;
	}
	else {
		const m: null = x;
	} }
	function d(x: {
		a: 1;
	} | {
		a: 1;
	}[]) { if (Array.isArray(x)) {
		const n: null = x;
	}
	else {
		const m: null = x;
	} }
	function e(x: unknown) { if (Array.isArray(x)) {
		const n: null = x;
	}
	else {
		const m: null = x;
	} }
	function f<T>(x: T | T[]) { if (Array.isArray(x)) {
		const n: null = x;
	}
	else {
		const m: null = x;
	} return Array.isArray(x) ? x : [x]; }
	function g(x: {
		a: 1;
	}) { if (Array.isArray(x)) {
		const n: null = x;
	}
	else {
		const m: null = x;
	} }
	function h(x: readonly string[]) { if (Array.isArray(x)) {
		const n: null = x;
	}
	else {
		const m: null = x;
	} }
	function i(x: string | readonly [
		number,
		string
	] | undefined) { if (!Array.isArray(x)) {
		const n: null = x;
		return;
	} const m: null = x; }
}
