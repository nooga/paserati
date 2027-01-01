// What such a loop leaves behind.
export {};
declare const xs: string[];
declare function f(s: string): string | null;
function a() { let p: string | null = null; for (const x of xs) {
	if (p !== null)
		p.length;
	p = x;
} p.length; if (p)
	p.length; }
function b() { let p: string | undefined; for (const x of xs) {
	p?.length;
	p = x;
} return p.length; }
function c() { let p: string | undefined; for (const x of xs) {
	if (x) {
		p = x;
		break;
	}
} p.length; }
function d() { let p: string | null = "a"; for (const x of xs) {
	p.length;
	p = f(p);
} p.length; }
function e() { let p: string | null = "a"; for (const x of xs) {
	p.length;
	if (x) {
		p = null;
		break;
	}
	p = x;
} p.length; }
function g() { let p: string | null = "a"; for (const x of xs) {
	p.length;
	if (x) {
		p = null;
		continue;
	}
	p = x;
} }
function h() { let p: string | null = null; for (p of xs) {
	p.length;
} p.length; }
function i() { let p: string | null = "s"; for (const [q] of [[1]]) {
	p.length;
	p = q > 1 ? null : "x";
	if (p === null)
		throw 1;
	p.length;
} p.length; }
function j() { let p: string | number = 1; for (const k in { a: 1 }) {
	p.toFixed();
	p = k;
} p.toFixed(); }
function k() { let p: string | number = 1; for (const k in { a: 1 }) {
	p.toFixed();
	p = k.length;
} p.toFixed(); }
function l() { let last: {
	v: number;
} | undefined; let n = 0; for (const x of xs) {
	if (last && last.v > 1)
		n += last.v;
	last = { v: x.length };
} return last?.v ?? n; }
function m() { let cur: {
	next: typeof cur | null;
} | null = null as any; for (const x of xs) {
	if (!cur)
		return;
	cur = cur.next;
} }
async function o(s: AsyncIterable<string>) { let p: string | null = null; for await (const x of s) {
	if (p)
		p.length;
	p = x;
} p.length; }
