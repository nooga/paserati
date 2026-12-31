// Type arguments and non-null assertions inside an optional chain.
declare class U {
	maybe(): this | null;
	v<T>(t: T): T;
	w(n: number): number;
}
new U().maybe()?.v<number>(1).toFixed();
new U().maybe()?.v(1).toFixed();
new U().maybe()?.w(1);
declare const u: U | null;
u?.v<number>(1).toFixed();
u?.v(1);
declare const o: {
	f?: <T>(t: T) => T;
} | null;
o?.f?.<number>(1);
u?.v<number>("a");
class P {
	p = () => this;
	n = 1;
	q = () => { return this; };
	r = [this];
	h = (k: string) => { this.n++; return this; };
}
class Q extends P {
	z<T>(t: T) { return t; }
}
new Q().p().z<number>(1);
new Q().q().z(1);
new Q().h("a").h("b").z<string>("a");
const n1: null = new Q().p();
const n2: null = new P().q();
