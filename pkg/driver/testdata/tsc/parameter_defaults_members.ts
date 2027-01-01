// overrides, inheritance, interfaces
class Base { size(n = 1) { return n; } make(opts = { a: 1, b: "x" }) { return opts.a; } }
class D1 extends Base { size(n: string) { return 1; } }
class D2 extends Base { size(n = 2) { return n + super.size(); } make(o = { a: 2, b: "y" }) { return super.make(o); } }
class D3 extends Base { size(n = "x") { return 1; } }
interface HasM { m(x?: number): void }
class I1 implements HasM { m(x = 1) {} }
class I2 implements HasM { m(x = "s") {} }
const impl: HasM = { m(x = 1) { x.toFixed(); } };
const impl2: HasM = { m(x) { x.toFixed(); } };
abstract class Shape { constructor(protected name = "shape", protected dims = [0, 0]) {} abstract area(scale?: number): number; describe(pre = "", post = this.name) { return pre + this.dims.map(d => d.toFixed()).join() + post; } }
class Sq extends Shape { constructor(private s = 1) { super("sq", [s, s]); } area(scale = 1) { return this.s * this.s * scale; } }
new Sq(2).area(3);
new Sq("2");
new Sq().area("x");
new Sq().describe(1);
class Sq2 extends Shape { constructor() { super(1); } area() { return 1; } }
function over(a: string): string;
function over(a?: number): number;
function over(a: any = 1): any { return a; }
over("x").length;
over().toFixed();
over(true);
type P = Parameters<typeof greet>;
function greet(a = 1, b = "x", ...r: number[]) { }
const p1: P = [1, "x", 2];
const p2: P = ["1"];
const p3: P = [];
greet(...p1);
const f1 = (x = 1) => x;
const f2: (x: number) => number = f1;
const f3: () => number = f1;
const f4: (x: string) => number = f1;
type R = ReturnType<typeof f1>;
const r: R = "x";
const handlers = { onClick(e = { x: 0, y: 0 }) { return e.x; }, onKey: (k = "a", mods = [] as string[]) => mods.includes(k) };
handlers.onClick({ x: 1, y: 2 });
handlers.onClick({ x: 1 });
handlers.onKey("x", ["a"]);
handlers.onKey("x", [1]);
function* g(n = 3) { for (let i = 0; i < n; i++) yield i; }
[...g(2)];
g("x");
async function af(url = "/", init: { m?: string } = {}) { return url + init.m; } af(1);
af("x", { m: 1 });
const curried = (a = 1) => (b = a) => (c = b + 1) => a + b + c;
curried(1)(2)(3).toFixed();
curried(1)("x");
curried()()("y");
function cond(a = Math.random() > 0.5 ? "x" : 1) { return a; }
cond("y");
cond(2);
cond(true);
function lits(a = "x" as const, b = 1 as 1 | 2, c = <const>["a", "b"]) { }
lits("x", 2, ["a", "b"]);
lits("y");
lits("x", 3);
const key = "k";
function constDef(k = key, n = -1, t = `x`, bi = 10n) { }
constDef("other", 5, "z", 3n);
constDef(1);
constDef("a", "b");
let mut = 5;
function m(a = mut, b = () => mut) { return b() + a; } m(1, () => 2);
m("x");
m(1, () => "x");
function assign(a = 1) { a = 2; a = "x"; }
function narrow(a = 1 as number | string) { if (typeof a === "string") a.length; else a.toFixed(); a.length; }
function usesLater(a = later(), b = new Late()) { return a.toFixed() + b.v; }
function later() { return 1; }
class Late { v = "x" }
usesLater(1, new Late());
usesLater("x");
usesLater(1, { v: 1 });
function fnDefault(cb = function (x: number, y = 2) { return x + y; }) { return cb(1); }
fnDefault((x) => x);
fnDefault(() => "x");
fnDefault((a: string) => 1);
function selfRef(a = selfRef) { }
function other({ a = 1, ...rest } = { b: 2 } as { a?: number; b: number; c?: string }) { rest.b.toFixed(); rest.c?.length; rest.a; }
export const exp = (a = 1, { b } = { b: "x" }) => a + b.length;
exp(1, { b: "q" });
exp(1, { b: 2 });
export default function (x = 0) { return x; }

