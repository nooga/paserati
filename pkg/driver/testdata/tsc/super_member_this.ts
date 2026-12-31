class A { m(): this { return this; } n() { return this; } }
class B extends A { x = 1; m(): this { return super.m(); } k() { return super.n().x; } j(): this { const s = super.m(); s.x; return s; } }
class C<T> { v?: T; m(t: T): this { return this; } } class D<T> extends C<T> { y = 1; m(t: T): this { return super.m(t); } z() { return super.m(this.v!).y; } }
class E extends Set<string> { q = 1; w() { return super.add("a").q; } add(v: string): this { return super.add(v); } }
class F extends A { x = 1; k(): string { return super.n().x; } j(): this { const s = super.m(); s.nope; return s; } }
class G extends Set<string> { q = 1; w(): string { return super.add("a").q; } add(v: string): this { return super.add(1); } }
class H extends Map<string, number> { extra() { return 1; } } const h1: string = new H().set("a", 1).extra(); new H().set("a", "b"); new H().set("a", 1).none; const h2: H = new Map<string, number>().set("a", 1);
interface I { m(): this } interface ICtor { new(): I } declare const IC: ICtor; class X extends IC { extra() { return 1; } } const i1: number = new X().m().extra(); const i2: string = new X().m().extra();
