// new of generic classes, constructors checked against their arguments.
type S = {
	w: [
		string,
		unknown
	][];
	o?: [
		string,
		"a" | "d"
	];
	n?: number;
};
class Q<T extends string, R = {
	x: T;
}> {
	constructor(readonly t: T, readonly s: S) { }
	a(k: string, v: number): Q<T, R> { return new Q(this.t, { ...this.s, w: [...this.s.w, [k, v]] }); }
	b(k: string): Q<T, R> { return new Q(this.t, { ...this.s, o: [k, "a"] }); }
	c(): Q<T, R> { return new Q(this.t, { ...this.s, n: 1 }); }
	d(): Q<T, R> { return new Q<T, R>(this.t, this.s); }
	e(): Q<T, R> { const q: Q<T, R> = new Q(this.t, this.s); return q; }
	f(k: string): Q<T, R> { return new Q<T, R>(this.t, { w: [[k, 1]], o: [k, "d"] }); }
	r!: R;
}
function g(q: Q<"a">): Q<"a", number> { return new Q(q.t, { w: [], o: ["x", "d"] }); }
const z: 0 = new Q("a", { w: [["x", 1]] });
declare function mk<T, R = T[]>(t: T, s: S): Q<"a", R> & {
	t2: T;
};
class B<T, R = T> {
	constructor(readonly t: T) { }
	a(): B<T, R> { return new B(this.t); }
	static of<T>(t: T): B<T> { return new B(t); }
	map<U>(f: (t: T) => U): B<U, R> { return new B(f(this.t)); }
	r!: R;
	bad(): B<T, R> { return new B("x"); }
	bad2(): B<T, string> { return new B<T, number>(this.t); }
}
