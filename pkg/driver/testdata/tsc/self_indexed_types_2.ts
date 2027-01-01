// Generic types that read members of themselves.
type T1 = {
	a: number;
	b: T1["a"];
	c: {
		d: T1["b"][];
	};
};
const t1: T1 = { a: 1, b: 2, c: { d: [1] } };
const t2: T1 = { a: 1, b: "", c: { d: [""] } };
type T3<X> = {
	v: X;
	w: T3<X>["v"];
	u?: T3<X>["w"][];
};
const t3: T3<string> = { v: "", w: "", u: [""] };
const t4: T3<string> = { v: "", w: 1, u: [1] };
interface I1<X> {
	v: X;
	on(e: I1<X>["v"]): void;
	h: Map<string, I1<X>["v"]>;
}
declare const i1: I1<Date>;
i1.on(new Date());
i1.on(1);
i1.h.get("")?.getTime();
i1.h.get("")?.foo;
class Em<E extends Record<string, unknown[]>> {
	private m: {
		[K in keyof E]?: ((...a: E[K]) => void)[];
	} = {};
	on<K extends keyof E>(k: K, f: (...a: E[K]) => void) { (this.m[k] ??= []).push(f); return this; }
	emit<K extends keyof E>(k: K, ...a: E[K]) { this.m[k]?.forEach(f => f(...a)); }
}
new Em<{
	x: [
		number
	];
}>().on("x", n => n.toFixed()).emit("x", 1);
new Em<{
	x: [
		number
	];
}>().emit("x", "");
