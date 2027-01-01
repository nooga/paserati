// A member whose type is a literal takes only that literal.
export {};
declare const a: {
	n: 1;
};
a.n = 0;
declare const b: Pick<{
	n: 1;
}, "n">;
b.n = 0;
declare const c: Pick<[
	number
], "length">;
c.length = 0;
c.length = "a";
c["length"] = 0;
declare const d: {
	length: [
		number
	]["length"];
};
d.length = 0;
d.length = "s";
class C {
	k = "a";
	readonly r = 1;
	p: "x" | "y" = "x";
	n = 1;
	s: string | null = null;
	static z = 0;
	set() { this.k = "b"; this.p = "y"; this.p = "q"; this.n = 2; this.s = "a"; this.s = null; C.z = 3; }
}
const o = { a: 1, b: "s", c: null, d: true, e: [] as number[] };
o.a = 2;
o.b = "t";
o.d = false;
o.c = null;
o.a += 1;
o.b += "x";
const fr = { m: "GET" as const, q: "l" as "l" | "r" };
fr.m = "POST";
fr.q = "r";
fr.m = "GET";
let st: {
	mode: "a" | "b";
	n?: 1 | 2;
} = { mode: "a" };
st.mode = "b";
st.n = 2;
st.n = 3;
st.n = undefined;
if (st.mode === "b") {
	st.mode = "a";
}
st.n ??= 1;
st.n ||= 4;
st.n &&= 1;
namespace Lengths {
	type B = Pick<[
		number
	], 'length'>;
	declare const b: B;
	b.length = 0;
	const z: B = { length: 0 };
	const y: 0 = b.length;
	type L = [
		number
	]["length"];
	const l: L = 0;
	type M<T> = {
		[K in "length" & keyof T]: T[K];
	};
	declare const m: M<[
		1,
		2
	]>;
	const q: 0 = m.length;
	m.length = 0;
}
