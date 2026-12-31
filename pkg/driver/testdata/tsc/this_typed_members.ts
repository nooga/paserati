// Members declared with `this`, or initialized with something made of it, and
// fields initialized with an instance of the class that declares them.
namespace N1 {
	class C {
		self: this = this;
		c: C = new C();
		foo(): this { return this; }
		f1() { this.c = this.self; this.self = this; this.self = this.foo(); }
	}
	class D extends C {
		self1: this = this;
		self2: this = this.self;
		d: D = new D();
		bar() { this.self = this.self1; this.self1 = this.self; this.d = this.self; this.self = this.d; this.c = this.d; }
	}
}
namespace N2 {
	class C {
		self: this = this;
		foo(): this { return this; }
		f1() { const n: null = this.self; this.self = this; }
	}
	class E {
		next?: this;
		prev: this | null = null;
		add(n: this) { this.next = n; n.prev = this; return n; }
	}
	class F {
		parent = this;
		kids = [this];
		add(k: this) { this.kids.push(k); this.parent = k; this.kids = [k, this]; }
	}
	const f = new F();
	f.add(new F());
	f.parent.add(f);
	f.kids = [f];
}
namespace N3 {
	class C {
		self: this = this;
		foo(): this { return this; }
	}
	class G {
		self: this | null = this;
	}
	class H<T> {
		self: this = this;
		all: this[] = [this];
		t?: T;
	}
}
namespace N4 {
	class C {
		c = new C();
		self = this;
		f() { this.c = this; }
	}
	class D {
		d: D = new D();
		self = this;
		f() { this.d = this; }
	}
	class E {
		self = this;
		f() { let e = new E(); e = this; let g: E = this; g = this.self; const h: E = new E(); }
	}
	let e: E = new E();
	e = e.self;
	class E2 extends E {
		x = 1;
	}
	e = new E2();
	e = new E2().self;
	interface I {
		self: I;
	}
	const i: I = new E();
	const j: I = new E2();
	class T {
		p?: T;
		self = this;
		kids: T[] = [];
		add(k: T) { this.kids.push(k); k.p = this; const r: T = this.p ?? this; return r; }
	}
}
namespace N5 {
	class N<T> {
		next: N<T> | null = null;
		end = new N<number>();
		other: N<string> = new N<string>();
		mk() { this.end = new N<number>(); this.next = new N<T>(); }
	}
	class M<T> {
		m: M<T> = new M<T>();
		k: M<number> = new M();
	}
	class S {
		static one = new S();
		static two: S = new S();
		x = 1;
	}
	S.one.x.toFixed();
	S.two = S.one;
	const bad: null = S.one;
	const X = class Y {
		y = new Y();
		z: Y = new Y();
		q() { this.y = this; }
	};
}
namespace N6 {
	class H1 {
		all: this[] = [this];
	}
	class H2<T> {
		all: this[] = [this];
		t?: T;
	}
	class H3 {
		self: this = this;
		all: this[] = [this];
	}
	class H4 {
		self: this = this;
		all: H4[] = [this];
		m = new Map<string, this>();
	}
}
