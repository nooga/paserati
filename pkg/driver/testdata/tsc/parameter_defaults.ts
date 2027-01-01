// Everyday code with defaults
interface Opts { retries?: number; delay?: number; onError?: (e: Error) => void }
async function retry<T>(fn: () => Promise<T>, { retries = 3, delay = 100, onError }: Opts = {}): Promise<T> {
  for (let i = 0; i < retries; i++) { try { return await fn(); } catch (e) { onError?.(e as Error); await new Promise(r => setTimeout(r, delay * i)); } }
  throw new Error("x");
}
const DEFAULTS = { page: 1, size: 20, sort: "asc" as "asc" | "desc" };
function paginate<T>(items: T[], opts = DEFAULTS) { const { page, size } = opts; return items.slice((page - 1) * size, page * size); }
paginate([1, 2], { page: 2, size: 1, sort: "desc" }).map(x => x.toFixed());
paginate([1, 2], { page: 2, size: 1, sort: "up" });
function greet(name = "world", times = 1, sep = name + ", ") { return Array(times).fill(name).join(sep); }
greet(undefined, 2);
greet("a", "b");
greet("a", 1, 2);
class Logger {
  constructor(private prefix = "log", public level = 0, readonly tags: string[] = []) {}
  log(msg: string, lvl = this.level) { if (lvl >= this.level) console.log(this.prefix.toUpperCase(), msg, this.tags.length); }
  child(extra = this.prefix + ":child") { return new Logger(extra, this.level, [...this.tags, extra]); }
}
new Logger("a", 1).child().log("x", 2);
new Logger(1);
new Logger().log("x", "y");
new Logger().level = "x";
const debounce = <A extends unknown[]>(fn: (...a: A) => void, ms = 100) => { let t: ReturnType<typeof setTimeout> | undefined; return (...a: A) => { clearTimeout(t); t = setTimeout(() => fn(...a), ms); }; };
debounce((x: number) => {}, 5)(1);
debounce((x: number) => {}, "5")(1);
const memo = (fn = (x: number) => x * 2, cache = new Map<number, number>()) => (n: number) => { const h = cache.get(n); if (h !== undefined) return h; const r = fn(n); cache.set(n, r); return r; };
memo()(1).toFixed();
memo(x => x + 1)(2);
memo(x => "s")(2);
memo(undefined, new Map<string, number>());
function tree(depth = 0, parent: { d: number } | null = null, kids = [1, 2, 3].map(x => x + depth)) { parent?.d; return kids; }
tree(1, { d: 1 }, [1]);
tree(1, null, ["x"]);
function area({ w = 1, h = 1 } = {}) { return w * h; }
area({ w: 2 });
area({});
area();
area({ w: "x" });
area({ z: 1 });
function area2({ w, h } = { w: 1, h: 1 }) { return w * h; }
area2({ w: 2 });
area2({ w: 1, h: 2 });
function coords([x, y] = [0, 0], [z = "q"]: [string?] = []) { return x + y + z.length; }
coords([1, 2]);
coords([1]);
coords(["a", 1]);
const o = { inc(by = 1) { return this.n + by; }, n: 1, cb: (s = "x") => s.length };
o.inc("x");
o.cb(1);
o.inc();
o.cb();
function rec(n = 0): number { return n > 5 ? n : rec(n + 1); }
rec("x");
function un(flag = false, mode: "a" | "b" = "a", date = new Date(), re = /x/g) { return flag ? mode : date.getTime() + re.source; }
un(true, "b", new Date(), /y/);
un(1);
un(true, "c");
un(true, "a", "2020");
enum Color { Red, Green }
function paint(c = Color.Red) { return c === Color.Green; }
paint(Color.Green);
paint("Red");
function gen<T = string>(v: T[] = [], f = (x: T) => x) { return v.map(f); } gen([1]).length;
gen([1], x => "a");
function nul(a = null, b = undefined) { return a ?? b; }
nul(null, undefined);
nul(1);
function un2(a: string | undefined = undefined) { return a.length; }
type F = (a?: number, b?: string) => void;
const ff: F = (a = 1, b = "x") => { a.toFixed(); b.length; };
const ff2: F = (a = "x") => {};
[1, 2].reduce((acc = 0, x = 1) => acc + x, 0);
["a"].map((s = "q", i = 0) => s.repeat(i));
export {};

