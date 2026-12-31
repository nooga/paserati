// An object whose discriminant is a union of values relates as each of them.
export {};
type Sh = {
	kind: "c";
	r: number;
} | {
	kind: "s";
	w: number;
} | {
	kind: "n";
};
type K = "c" | "s";
declare const k: K;
declare const b: boolean;
declare const n: null | 1;
const a1: {
	kind: "c";
	r: number;
} | {
	kind: "s";
	r: number;
} = { kind: k, r: 1 };
const a2: Sh = { kind: k, r: 1 };
const a3: Sh = { kind: k, r: 1, w: 2 };
const a4: {
	ok: true;
	v: number;
} | {
	ok: false;
	v: number;
} = { ok: b, v: 1 };
const a5: {
	v: null;
	x: string;
} | {
	v: 1;
	x: string;
} = { v: n, x: "" };
enum E {
	A,
	B
}
declare const e: E;
const a6: {
	e: E.A;
	x: 1;
} | {
	e: E.B;
	x: 1;
} = { e, x: 1 };
interface Rec {
	status: "on" | "off";
	id: number;
}
declare const rec: Rec;
const a7: {
	status: "on";
	id: number;
} | {
	status: "off";
	id: number;
} = rec;
const a8: {
	status: "on";
	id: number;
} | {
	status: "off";
	id: string;
} = rec;
function f(t: "add" | "del", id: number) { const act: {
	type: "add";
	id: number;
} | {
	type: "del";
	id: number;
} = { type: t, id }; return act; }
declare function rest(...xs: {
	a?: number;
}[]): void;
rest({ a: 1, b: 2 });
new Set([1]);
class R {
	constructor(...xs: {
		a?: number;
	}[]) { }
}
new R({ a: 1, c: 1 });
