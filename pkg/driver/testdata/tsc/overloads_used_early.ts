// Overloaded functions called above their declaration.
function a() { const s: string = over("x"); const n: number = over(1); return over("x").length; }
class K {
	m() { const n: number = over(1); return n; }
}
a().toFixed();
const v = over("x");
v.length;
function over(x: string): string;
function over(x: number): number;
function over(x: any) { return Math.random() > 1 ? x + "" : [x]; }
function b() { const s: string = over("x"); const w: null = over(1); }
{
	function c() { return o2(1).toFixed(); }
	c();
	function o2(x: string): string;
	function o2(x: number): number;
	function o2(x: any) { return Math.random() > 1 ? x + "" : [x]; }
}
namespace NS {
	export function c() { return o2(1).toFixed(); }
	c();
	export function o2(x: string): string;
	export function o2(x: number): number;
	export function o2(x: any) { return Math.random() > 1 ? x + "" : [x]; }
	o2("a").length;
}
NS.o2("a").length;
NS.o2(1).toFixed();
function outer() { const r = pick("a"); r.length; return pick; function pick(x: string): string; function pick(x: number): number; function pick(x: string | number): string | number { if (typeof x === "number")
	return pick(String(x)); return x; } }
outer()(1).toFixed();
