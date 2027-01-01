class Box<T> {
  static LIMIT = 10;
  size = 3;
  constructor(public items: T[] = [], readonly max = Box.LIMIT, private name = DEFAULT_NAME) {}
  take(n = this.size, from = this.items.length) { const s: string = n; return this.items.slice(from, n); }
  find(pred = (x: T) => true) { return this.items.filter(pred); }
  grow<U>(by = this.size, extra?: U) { return by; }
  label() { const n: number = this.name; return n; }
}
const DEFAULT_NAME = "box";
const bx = new Box([1, 2], 5);
bx.take("a");
bx.grow("a");
const mx: string = bx.max;
new Box([1], "x");
function useIt(b = new Box<string>()) { const n: number = b.items[0]; return b; }
useIt(3);
function opts({ retries = 3, label = "x", nested: { deep = true } = {} } = {}) {
  const a: string = retries; const b: number = label; const c: string = deep;
}
opts({ retries: "a" });
opts({ retries: 1, nested: { deep: 1 } });
type Handler = (ev: string, n: number) => void;
const h1: Handler = (ev, n = 3) => { const q: string = n; };
const h2: Handler = (ev = 5, n) => {};
const arr = [1, 2, 3].map((x, i = 0) => { const q: string = i; return x; });
enum Color { Red, Blue }
function paint(c = Color.Red) { const s: string = c; }
paint(Color.Blue);
paint("x");
function cb(f = (a: number) => a + 1, g = () => {}) { const s: string = f(1); return g(); }
cb((a) => a * 2);
cb((a) => "x");
function un(a = undefined, b = null) { const s: string = a; const t: string = b; }
function cond(a = Math.random() > 0.5 ? "a" : "b", t = `x${1}`, big = 10n, re = /x/) {
  const n: number = a; const m: number = t; const o: number = big; const p: number = re;
}
cond("zzz");
abstract class Base { greet(name = "world") { return name; } }
class Sub extends Base { greet(name = 5) { return "x"; } }
const obj = {
  base: 10,
  add(n = 1) { const s: string = n; return this.base + n; },
  sub: function (n = 1) { const s: string = n; return n; },
  arrow: (n = 1) => { const s: string = n; return n; },
};
obj.add("x"); obj.sub("x"); obj.arrow("x");
function gen<T>(x: T, y = x, z = [x]) { const s: string = y; return z; }
const g1: string = gen(1);
gen(1, "a");
export default function (n = 1) { const s: string = n; }
const asConst = (m = "GET" as const, mode = "a" as "a" | "b") => { const q: number = m; const r: number = mode; };
asConst("POST");
asConst("GET", "b");
function early(a = b, b = 1) { }
function req(a: number, b = a * 2, c = { a, b }) { const s: string = c.b; const t: string = b; }
req();
