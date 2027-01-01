// Visitors keyed by the kind of a union.
type E = {
	t: "n";
	v: number;
} | {
	t: "s";
	w: string;
} | {
	t: "b";
	l: E;
	r: E;
};
type Of<T extends E["t"]> = Extract<E, {
	t: T;
}>;
type V<R, C = void> = {
	[K in E["t"]]: (e: Of<K>, c: C) => R;
};
declare function vis<R, C>(e: E, v: V<R, C>, c: C): R;
declare const ev: V<number, string>;
declare const e: E;
const q1: 0 = vis(e, ev, "a");
const q2: 0 = vis<number, string>(e, ev, "a");
const ev2: V<number, string> = { n: e => e.v, s: (e, c) => c.length, b(e, c) { return vis(e.l, this, c) + vis(e.r, ev2, c); } };
const q3: 0 = ev.n;
const q4: 0 = ev;
vis(e, { n: () => 1, s: () => 2, b: () => 3 }, 1);
vis(e, ev, 1);
