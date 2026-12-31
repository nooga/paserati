// Functions and methods without a return type, used before their bodies are
// reached.
class A {
	b() { return this.c(); }
	d() { return this.items().map(x => x + 1).filter((x) => x > 1); }
	c() { return 1; }
	items() { return [1]; }
	get g() { return this.items(); }
	h() { return this.g.map(x => x.toFixed()); }
}
const n1: null = new A().b();
const n2: null = new A().d();
const n3: null = new A().g;
const n4: null = new A().h();
class V {
	constructor(public x: number) { }
	add(o: V) { return new V(this.x + o.x); }
	clone() { const c = new V(this.x); return c; }
	scale(n: number) { return this.clone().add(this); }
	static zero() { return new V(0); }
	static of(n: number) { return V.zero().add(new V(n)); }
}
const n5: null = new V(1).add(new V(2));
const n6: null = new V(1).clone();
const n7: null = new V(1).scale(1);
const n8: null = V.zero();
const n9: null = V.of(1);
class N<T> {
	kids: N<T>[] = [];
	constructor(public v: T) { }
	parent() { return this.kids[0]; }
	wrap() { return new N(this.v); }
	first() { return this.kids[0]?.v; }
	find(f: (v: T) => boolean) { return this.kids.find(k => f(k.v)); }
}
const m1: null = new N(1).parent();
const m2: null = new N(1).wrap();
const m3: null = new N(1).first();
const m4: null = new N(1).find(v => v > 1);
class E {
	p = () => this;
	m() { return Math.random() > 1 ? this : null; }
	arr() { return [this]; }
	self() { const s = this; return s; }
	obj() { return { me: this, n: 1 }; }
	async as() { return this; }
	mm() { return this.m(); }
	or() { return this.m() ?? this; }
	w() { return this.withK("a"); }
	withK(k: string) { return this; }
}
class E2 extends E {
	e2() { return 1; }
}
declare const e: E2;
e.m()?.e2();
e.arr()[0].e2();
e.self().e2();
e.obj().me.e2();
e.as().then(x => x.e2());
e.mm()?.e2();
e.or().e2();
e.p().e2();
e.w().e2();
const q1: null = e.m();
const q2: null = e.arr();
const q4: null = e.obj();
const q5: null = e.as();
const q6: null = e.mm();
const q7: null = e.or();
const q8: null = e.p();
const q9: null = e.w();
const o = { a() { return this; }, b() { return this.c(); }, c() { return 1; }, n: 1, d() { return this.n; } };
const r1: null = o.a();
function f1() { return f2(); }
function f2() { return [1]; }
const r4: null = f1();
f1().map(x => x.toFixed());
{
	const r5: null = g1();
	function g1() { return g2(); }
	function g2() { return [1]; }
}
class P {
	run() { return this.go(1).then(x => x.trim()); }
	async go(n: number) { return "a"; }
	gen() { return this.g2(); }
	*g2() { yield 1; }
}
const s1: null = new P().run();
const s2: null = new P().go(1);
const s3: null = new P().gen();
class R {
	fact(n: number): number { return n <= 1 ? 1 : n * this.fact(n - 1); }
	walk(n: number) { if (n > 0)
		this.walk(n - 1); }
	even(n: number) { return n === 0 ? true : this.odd(n - 1); }
	odd(n: number) { return n === 0 ? false : this.even(n - 1); }
}
