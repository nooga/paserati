// async: queue, pool, cache, event bus, streams
export {};
type Listener<A extends unknown[]> = (...args: A) => void;
class Emitter<E extends Record<string, unknown[]>> {
  #map: { [K in keyof E]?: Set<Listener<E[K]>> } = {};
  on<K extends keyof E>(k: K, f: Listener<E[K]>): () => void {
    const set = (this.#map[k] ??= new Set());
    set.add(f);
    return () => { set.delete(f); if (!set.size) delete this.#map[k]; };
  }
  once<K extends keyof E>(k: K, f: Listener<E[K]>) { const off = this.on(k, (...a) => { off(); f(...a); }); return off; }
  emit<K extends keyof E>(k: K, ...args: E[K]): boolean { const s = this.#map[k]; if (!s) return false; for (const f of [...s]) f(...args); return s.size > 0; }
  async wait<K extends keyof E>(k: K, ms?: number): Promise<E[K]> {
    return new Promise((resolve, reject) => {
      const timer = ms === undefined ? undefined : setTimeout(() => { off(); reject(new Error("timeout")); }, ms);
      const off = this.once(k, (...a) => { clearTimeout(timer); resolve(a); });
    });
  }
}
type Events = { open: []; data: [chunk: Uint8Array, last: boolean]; error: [Error]; close: [code?: number] };
const bus = new Emitter<Events>();
bus.on("data", (chunk, last) => { if (last) chunk.byteLength.toFixed(); });
bus.emit("open"); bus.emit("data", new Uint8Array(1), true); bus.emit("close");
bus.emit("data", new Uint8Array(1));
bus.emit("nope");
bus.wait("data", 10).then(([c, l]) => [c.length, l] as const).then(([n]) => n.toFixed());

class Pool {
  private active = 0; private readonly waiting: (() => void)[] = [];
  constructor(private readonly max: number) {}
  async run<T>(f: () => Promise<T> | T): Promise<T> {
    if (this.active >= this.max) await new Promise<void>((r) => this.waiting.push(r));
    this.active++;
    try { return await f(); } finally { this.active--; this.waiting.shift()?.(); }
  }
  map<T, R>(xs: Iterable<T>, f: (x: T, i: number) => Promise<R>): Promise<R[]> { return Promise.all(Array.from(xs, (x, i) => this.run(() => f(x, i)))); }
}
const pool = new Pool(2);
pool.map(["a", "b"], async (s, i) => ({ s, i })).then((rs) => rs.map((r) => r.s.length + r.i));
pool.map([1], async (n) => n.length);
async function sizes() { const { a, b } = Object.fromEntries(await pool.map(["a", "b"], async (k) => [k, k.length] as const)); return a + b; }

type Entry<V> = { state: "pending"; promise: Promise<V> } | { state: "ok"; value: V; at: number } | { state: "err"; error: Error; at: number };
class Cache<K extends string | number, V> {
  private readonly m = new Map<K, Entry<V>>();
  constructor(private readonly load: (k: K) => Promise<V>, private readonly ttl = 1000) {}
  async get(k: K): Promise<V> {
    const e = this.m.get(k);
    switch (e?.state) {
      case "pending": return e.promise;
      case "ok": if (Date.now() - e.at < this.ttl) return e.value; break;
      case "err": if (Date.now() - e.at < this.ttl) throw e.error;
    }
    const promise = this.load(k).then(
      (value) => { this.m.set(k, { state: "ok", value, at: Date.now() }); return value; },
      (err: unknown) => { const error = err instanceof Error ? err : new Error(String(err)); this.m.set(k, { state: "err", error, at: Date.now() }); throw error; });
    this.m.set(k, { state: "pending", promise });
    return promise;
  }
  peek(k: K) { const e = this.m.get(k); return e?.state === "ok" ? e.value : undefined; }
  get stats() { const out = { pending: 0, ok: 0, err: 0 }; for (const { state } of this.m.values()) out[state]++; return out; }
}
const cache = new Cache(async (id: number) => ({ id, name: `n${id}` }));
cache.get(1).then((u) => u.name.trim());
cache.get("1");
cache.peek(1).name;
const { ok, err }: { ok: number; err: string } = cache.stats;

async function* chunks<T>(src: AsyncIterable<T> | Iterable<T>, n: number): AsyncGenerator<T[], number> { let buf: T[] = [], count = 0; for await (const x of src) { buf.push(x); if (buf.length === n) { yield buf; buf = []; count++; } } if (buf.length) { yield buf; count++; } return count; }
async function consume() { let total = 0; for await (const c of chunks([1, 2, 3], 2)) total += c.reduce((a, b) => a + b); const it = chunks("abc", 2); const first = await it.next(); if (first.done) first.value.toFixed(); else first.value.join(); return total; }
const debounce = <A extends unknown[]>(f: (...a: A) => void, ms: number) => { let t: ReturnType<typeof setTimeout> | undefined; const d = (...a: A) => { clearTimeout(t); t = setTimeout(() => f(...a), ms); }; d.cancel = () => clearTimeout(t); d.flush = (...a: A) => { d.cancel(); f(...a); }; return d; };
const save = debounce((id: number, text: string) => console.log(id, text), 100);
save(1, "a"); save.cancel(); save.flush(1, "b"); save("1", "a"); save.stop();
const memo = <A extends readonly (string | number)[], R>(f: (...a: A) => R) => { const m = new Map<string, R>(); return (...a: A): R => { const k = a.join("|"); if (m.has(k)) return m.get(k)!; const r = f(...a); m.set(k, r); return r; }; };
memo((a: number, b: number) => a * b)(1, 2).toFixed(); memo((a: number) => a)("x");
const sleep = (ms: number, signal?: AbortSignal) => new Promise<void>((res, rej) => { const t = setTimeout(res, ms); signal?.addEventListener("abort", () => { clearTimeout(t); rej(signal.reason); }, { once: true }); });
const race = async <T,>(p: Promise<T>, ms: number): Promise<T | "timeout"> => Promise.race([p, sleep(ms).then(() => "timeout" as const)]);
race(Promise.resolve(1), 5).then((r) => (r === "timeout" ? 0 : r.toFixed()));
race(Promise.resolve(1), 5).then((r) => r.toFixed());
