// Receivers of methods that declare `this`.
class K {
	n = 1;
	m(this: K, x: string) { return this.n + x; }
	p(this: this, y: number) { return y; }
	g<T extends K>(this: T): T { return this; }
	v(this: void) { return 1; }
}
const k = new K();
k.m("a");
k.p(1);
k.g().n;
k.v();
const { m, v } = k;
m("a");
v();
const f = k.p;
f(1);
class L extends K {
	z = 1;
}
new L().g().z;
new L().m("a");
new L().p(1);
interface Thenish {
	then(this: Thenish, cb: () => void): void;
}
declare const th: Thenish;
th.then(() => { });
const { then } = th;
then(() => { });
const o = { a: 1, m(this: {
		a: number;
	}, b: number) { return this.a + b; } };
o.m(1);
const om = o.m;
om(1);
om.call({ a: 2 }, 1);
om.call({ a: 2, c: 1 }, 1);
class Btn {
	handlers: ((this: Btn) => void)[] = [];
	fire() { this.handlers.forEach(h => h.call(this)); this.handlers[0].apply(this); }
}
class G<T> {
	value!: T;
	get(this: G<T>): T { return this.value; }
	static make(this: typeof G) { return new this(); }
}
new G<number>().get().toFixed();
G.make();
class J {
	priv = 1;
	run(this: J) { return this.priv; }
	cb = this.run.bind(this);
	q() { setTimeout(this.run.bind(this), 1); return this.cb().toFixed(); }
}
