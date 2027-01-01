// inheritance, abstract classes, mixins, interfaces, plugins, accessors
export {};
abstract class Shape { abstract readonly kind: string; abstract area(): number; constructor(protected name: string) {} describe(): string { return `${this.name} (${this.kind}): ${this.area().toFixed(2)}`; } static compare(a: Shape, b: Shape) { return a.area() - b.area(); } clone(): this { return Object.assign(Object.create(Object.getPrototypeOf(this)), this); } }
class Circle extends Shape { readonly kind = "circle"; constructor(public r: number) { super("c"); } area() { return Math.PI * this.r ** 2; } override describe() { return super.describe() + ` r=${this.r}`; } }
class Rect extends Shape { readonly kind = "rect"; #w; #h; constructor(w: number, h = w) { super("r"); this.#w = w; this.#h = h; } area() { return this.#w * this.#h; } get size() { return { w: this.#w, h: this.#h }; } set size({ w, h }) { this.#w = w; this.#h = h; } static square(n: number) { return new this(n); } }
class Bad extends Shape { area() { return "1"; } }
const shapes = [new Circle(1), new Rect(1, 2), Rect.square(2)];
shapes.sort(Shape.compare).map((s) => (s.kind === "circle" ? s.r : s.size.w)).reduce((a, b) => a + b, 0);
new Shape("x"); new Circle(1).clone().r.toFixed(); new Rect(1).size = { w: 1 };
const total = shapes.reduce((n, s) => n + s.area(), 0); for (const s of shapes) if (s instanceof Circle) s.r++; else s.size = { ...s.size, w: 3 };
const byKind: Partial<Record<Shape["kind"], Shape[]>> = {}; for (const s of shapes) (byKind[s.kind] ??= []).push(s);

type Ctor<T = {}> = new (...args: any[]) => T;
function Timestamped<B extends Ctor>(Base: B) { return class extends Base { created = new Date(0); age(now = Date.now()) { return now - this.created.getTime(); } }; }
function Tagged<B extends Ctor<{ id: string }>>(Base: B) { return class Tagged extends Base { tags = new Set<string>(); tag(...ts: string[]) { ts.forEach((t) => this.tags.add(`${this.id}:${t}`)); return this; } }; }
class Entity { constructor(public id: string) {} equals(o: Entity) { return o.id === this.id; } }
class Post extends Tagged(Timestamped(Entity)) { title = ""; likes?: number; get slug() { return this.title.toLowerCase().replaceAll(" ", "-"); } like() { this.likes = (this.likes ?? 0) + 1; return this.likes; } }
const p = new Post("1"); p.tag("a").like().toFixed(); p.age().toFixed(); p.tags.has("a"); p.created.getTime(); p.equals(new Entity("1")); p.slug.length; p.slug = "x"; p.likes.toFixed(); p.nope;

interface Plugin<O = void> { name: string; setup(app: App, options: O): void | (() => void) }
interface App { readonly version: string; provide<T>(key: symbol | string, v: T): void; inject<T>(key: symbol | string, fallback: T): T; inject<T>(key: symbol | string): T | undefined; use(p: Plugin): this; use<O>(p: Plugin<O>, options: O): this }
const createApp = (): App => { const store = new Map<symbol | string, unknown>(); const installed = new Set<string>(); const app: App = { version: "1", provide(k, v) { store.set(k, v); }, inject<T>(k: symbol | string, d?: T) { return (store.has(k) ? store.get(k) : d) as T; }, use<O>(p: Plugin<O>, o?: O) { if (installed.has(p.name)) return this; installed.add(p.name); p.setup(this, o as O); return this; } }; return app; };
const logger: Plugin<{ prefix: string; level?: number }> = { name: "log", setup(app, { prefix, level = 1 }) { app.provide("log", (m: string) => console.log(prefix.repeat(level), m, app.version)); return () => console.log("bye"); } };
const noop: Plugin = { name: "noop", setup: () => {} };
createApp().use(noop).use(logger, { prefix: ">" }).inject("log", (m: string) => {})("x"); createApp().inject<number>("n")?.toFixed(); createApp().use(logger); createApp().use(logger, { prefix: 1 }); createApp().version = "2";

class Node2<T> { next: Node2<T> | null = null; constructor(public value: T) {} }
class LinkedList<T> implements Iterable<T> { #head: Node2<T> | null = null; #tail: Node2<T> | null = null; length = 0; static of<T>(...xs: T[]) { const l = new LinkedList<T>(); for (const x of xs) l.append(x); return l; } append(v: T) { const n = new Node2(v); if (this.#tail) this.#tail.next = n; else this.#head = n; this.#tail = n; this.length++; return this; } reverse() { let prev: Node2<T> | null = null, cur = this.#head; this.#tail = cur; while (cur) { const next: Node2<T> | null = cur.next; cur.next = prev; prev = cur; cur = next; } this.#head = prev; return this; } *[Symbol.iterator]() { for (let n = this.#head; n; n = n.next) yield n.value; } find(f: (v: T) => boolean): T | undefined { for (const v of this) if (f(v)) return v; } toArray() { return [...this]; } remove(v: T) { let prev: Node2<T> | null = null; for (let n = this.#head; n !== null; prev = n, n = n.next) { if (n.value !== v) continue; if (prev) prev.next = n.next; else this.#head = n.next; if (!n.next) this.#tail = prev; this.length--; return true; } return false; } }
LinkedList.of(1, 2).reverse().toArray().map((n) => n.toFixed()); LinkedList.of("a").find((s) => s.length > 1)?.trim(); const [first, ...others] = LinkedList.of(1, 2, 3); first.toFixed(); others.length; Math.max(...LinkedList.of(1)); new Set(LinkedList.of("x")).has("x");
class Temp { static #count = 0; static { Temp.#count = 1; } declare brand: "temp"; private _c = 0; get c() { return this._c; } set c(v: number | string) { this._c = Number(v); } get f() { return this._c * 9 / 5 + 32; } static get count() { return this.#count; } [Symbol.toPrimitive](hint: "number" | "string" | "default") { return hint === "string" ? `${this._c}C` : this._c; } toJSON() { return { c: this._c }; } }
const t = new Temp(); t.c = "5"; t.c.toFixed(); t.f = 1; Temp.count = 1; +t; `${t}`; JSON.stringify({ t }); t._c; Temp.count.toFixed(); t.c = true;
interface Visitor<R> { num(n: number): R; bin(op: "+" | "*", l: Expr, r: Expr): R; neg?(e: Expr): R } interface Expr { accept<R>(v: Visitor<R>): R }
class Num implements Expr { constructor(readonly n: number) {} accept<R>(v: Visitor<R>) { return v.num(this.n); } } class Bin implements Expr { constructor(readonly op: "+" | "*", readonly l: Expr, readonly r: Expr) {} accept<R>(v: Visitor<R>): R { return v.bin(this.op, this.l, this.r); } } class Nope implements Expr { accept(v: string) { return v; } }
const ev: Visitor<number> = { num: (n) => n, bin(op, l, r) { const a = l.accept(this), b = r.accept(this); return op === "+" ? a + b : a * b; } }; const show: Visitor<string> = { num: String, bin: (op, l, r) => `(${l.accept(show)} ${op} ${r.accept(show)})` }; const ex = new Bin("+", new Num(1), new Bin("*", new Num(2), new Num(3))); ex.accept(ev).toFixed(); ex.accept(show).trim(); ex.accept({ num: (n) => n > 1, bin: (_, l, r) => l.accept(ev) > 0 }); new Bin("-", ex, ex);
