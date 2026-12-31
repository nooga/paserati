// bind takes the types of the function it belongs to.
function add(a: number, b: number) { return a + b; }
const inc = add.bind(null, 1);
inc(2).toFixed();
inc("a");
const n1: null = inc;
const both = add.bind(undefined, 1, 2);
both().toFixed();
both(1);
const none = add.bind(null);
none(1, 2);
none(1);
add.bind(null, "a");
class Btn {
	label = "x";
	click(e: {
		x: number;
	}) { return this.label + e.x; }
	constructor() { this.click = this.click.bind(this); }
	on() { return this.click.bind(this); }
}
const h: (e: {
	x: number;
}) => string = new Btn().on();
h({ x: 1 }).trim();
new Btn().on()({ x: "a" });
function greet(this: {
	name: string;
}, g: string) { return g + this.name; }
const g1 = greet.bind({ name: "a" });
g1("hi").trim();
g1(1);
greet.bind({ nam: "a" });
greet.bind({ name: "b" }, "hi")().trim();
const log = console.log.bind(console);
log("a", 1);
const log2 = console.log.bind(console, "[x]");
log2(1, 2);
function id<T>(x: T): T { return x; }
const idb = id.bind(null);
const r = idb(1);
const n2: null = idb;
const opt = (a: string, b?: number, ...rest: boolean[]) => a;
const o1 = opt.bind(null, "a");
o1(1, true);
o1("x");
const o2 = opt.bind(null, "a", 1);
o2(true, false);
o2(1);
declare function over(a: string): string;
declare function over(a: number): number;
const ov = over.bind(null);
const n3: null = ov;
class P {
	constructor(public a: number, public b: string) { }
}
const P1 = P.bind(null, 1);
new P1("a").b.trim();
new P1(1);
[1, 2].map(add.bind(null, 1));
setTimeout(add.bind(null, 1, 2), 10);
const has = Object.prototype.hasOwnProperty.call.bind(Object.prototype.hasOwnProperty);
const slice = Array.prototype.slice.bind([1, 2]);
slice(1);
declare const anyf: Function;
anyf.bind(null)(1);
const cb: () => void = add.bind(null, 1, 2);
const { resolve } = Promise;
const rr = resolve.bind(Promise);
type F = (this: Date, a: number) => string;
declare const f: F;
const fb = f.bind(new Date());
fb(1).trim();
f.bind({});
function many(a: 1, b: 2, c: 3, d: 4, e: 5) { return a; }
many.bind(null, 1, 2, 3, 4)(5);
many.bind(null, 1, 2, 3, 4, 5)();
