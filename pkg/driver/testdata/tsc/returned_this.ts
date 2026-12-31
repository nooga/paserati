// What methods that return `this`, or something made of it, are to a caller: an
// instance of the class they are called on, whatever they do besides.
namespace N1 {
	class Ctx {
		private m = new Map<string, unknown>();
		get<T>(k: string): T | undefined { return this.m.get(k) as T | undefined; }
		set<T>(k: string, v: T) { this.m.set(k, v); return this; }
	}
	new Ctx().set("a", 1).get<number>("a")?.toFixed();
	new Ctx().set("a", 1).set("b", 2).get<string>("b")?.trim();
	const n1: null = new Ctx().set("a", 1);
	class QB<T> {
		private w: string[] = [];
		where(k: keyof T) { this.w.push(String(k)); return this; }
		select<K extends keyof T>(...k: K[]): QB<Pick<T, K>> { return this as any; }
		async run() { return [] as T[]; }
	}
	new QB<{
		a: number;
		b: string;
	}>().where("a").select<"a">("a").where("a").run().then(r => r[0].a.toFixed());
	class Base {
		tag(s: string) { return this; }
	}
	class Der extends Base {
		extra<T>(t: T) { return t; }
	}
	new Der().tag("x").extra<number>(1).toFixed();
	new Der().tag("a").foo;
	class Em<E extends Record<string, unknown>> {
		private h: {
			[K in keyof E]?: ((e: E[K]) => void)[];
		} = {};
		on<K extends keyof E>(k: K, f: (e: E[K]) => void) { (this.h[k] ??= []).push(f); return this; }
		emit<K extends keyof E>(k: K, e: E[K]) { this.h[k]?.forEach(f => f(e)); return this; }
	}
	new Em<{
		a: number;
		b: string;
	}>().on("a", x => x.toFixed()).on("b", x => x.trim()).emit("a", 1).emit<"b">("b", "x");
	new Em<{
		a: number;
	}>().on("a", x => x.trim()).emit("a", "s");
	class Late {
		b() { return this.a().c<number>(1); }
		a() { return this; }
		c<T>(t: T) { return t; }
	}
	new Late().b().toFixed();
	class S2 {
		static make() { return new this(); }
		go<T>() { return this; }
	}
	S2.make().go<number>().go<string>();
	class U {
		chain() { if (Math.random() > 1)
			return this; return this; }
		maybe() { return Math.random() > 1 ? this : null; }
		arr() { return [this]; }
		p = () => this;
		async as() { return this; }
		v<T>(t: T) { return t; }
	}
	new U().chain().v<number>(1).toFixed();
	new U().maybe()?.v<number>(1).toFixed();
	new U().arr()[0].v<number>(1).toFixed();
	new U().p().v<number>(1).toFixed();
	new U().as().then(u => u.v<string>("a").trim());
}
namespace N2 {
	class A {
		s() { return this; }
		m() { const x: null = this.s(); }
	}
	const n2: null = new A().s();
	class B {
		b() { const x: null = this.a(); return this.a(); }
		a() { return this; }
	}
	const n3: null = new B().b();
	class C<T> {
		a() { return this; }
		g(): T { return null!; }
	}
	const n4: null = new C<number>().a().g();
	class D extends A {
		d() { return 1; }
	}
	const n5: null = new D().s().d();
	const n6: null = new D().s();
	class E {
		p = () => this;
		m() { return Math.random() > 1 ? this : null; }
		arr() { return [this]; }
		get g() { return this; }
	}
	const n7: null = new E().p();
	const n8: null = new E().m();
	const n9: null = new E().arr();
	const na: null = new E().g;
	const o = { a() { return this; }, b() { return this.a().c(); }, c() { return 1; } };
	const nb: null = o.a();
	abstract class F {
		t() { return this; }
		abstract q(): void;
	}
	declare const f: F;
	const nd: null = f.t();
}
namespace N3 {
	class A {
		me() { return this; }
		n() { return 1; }
		g<T>(t: T) { return t; }
	}
	class B extends A {
		me() { return super.me(); }
		n() { return super.n(); }
		o() { return super.g("a"); }
		x = 1;
	}
	new B().me().x.toFixed();
	const z: null = new B().o();
	class C extends B {
		y = 2;
	}
	new C().me().y.toFixed();
	class Q {
		kids: this[] = [];
		add(k: this) { this.kids.push(k); return this; }
		first() { return this.kids[0]; }
		find(f: (q: this) => boolean) { return this.kids.find(f); }
		all() { return this.kids; }
		clone() { return new Q(); }
		map<T>(f: (q: this) => T) { return this.kids.map(f); }
	}
	class R extends Q {
		r = 1;
		add(k: this) { super.add(k); return this; }
	}
	new R().add(new R()).first().r.toFixed();
	new R().find(q => q.r > 1)?.r.toFixed();
	new R().all()[0].r;
	new R().map(q => q.r)[0].toFixed();
	new R().clone().r;
}
