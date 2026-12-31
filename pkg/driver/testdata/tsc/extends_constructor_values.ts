// Classes that extend a variable with construct signatures.
interface Box<T> {
	value: T;
	map<U>(f: (v: T) => U): Box<U>;
}
interface BoxConstructor {
	new <T>(v: T): Box<T>;
	new <T, U>(v: T, u: U): Box<T | U>;
	of<T>(v: T): Box<T>;
	readonly kind: "box";
}
declare const BoxC: BoxConstructor;
class SB extends BoxC<string> {
	constructor() { super("x"); }
	shout() { return this.value.toUpperCase(); }
}
const sb = new SB();
const n1: null = sb.value;
SB.of(1).value.toFixed();
const k: "box" = SB.kind;
sb.map(v => v.length).value.toFixed();
class NB extends BoxC<number> {
	f() { this.value.trim(); }
}
new NB("x");
new NB(1).value.toFixed();
class Bad extends BoxC {
}
class Bad3 extends BoxC<string, number, boolean> {
}
class SB2 extends BoxC<string, number> {
}
const n2: null = new SB2("a", 1).value;
class GB<T extends {
	id: number;
}> extends BoxC<T[]> {
	ids() { return this.value.map(v => v.id); }
}
new GB([{ id: 1 }]).ids()[0].toFixed();
function local() { const L: BoxConstructor = BoxC; class A extends L<number> {
	g() { return this.value.toFixed(); }
} return new A(1).g(); }
const Later = make();
class LL extends Later<string> {
	h() { return this.value.trim(); }
}
function make(): BoxConstructor { return BoxC; }
new LL("q").h().trim();
declare const Plain: {
	new (n: number): {
		n: number;
	};
};
class P1 extends Plain<string> {
}
class P2 extends Plain {
	z() { return this.n.toFixed(); }
}
new P2("s");
type Ctor<T = {}> = new (...args: any[]) => T;
function Timestamped<B extends Ctor>(Base: B) { return class extends Base {
	ts = Date.now();
}; }
class U {
	constructor(public name: string) { }
}
class TU extends Timestamped(U) {
	d() { return this.name + this.ts.toFixed(); }
}
new TU("a").ts.trim();
declare namespace NS {
	const Q: BoxConstructor;
}
class QQ extends NS.Q<boolean> {
	q() { return this.value === true; }
}
const n3: null = new QQ(true).value;
class NoName extends Missing<string> {
}
