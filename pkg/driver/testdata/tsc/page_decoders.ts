// json client, parsers, reducers, state machine, lenses
export {};
class HttpError extends Error { override name = "HttpError"; constructor(readonly status: number, message: string, readonly body?: unknown) { super(message); } static is(e: unknown): e is HttpError { return e instanceof HttpError; } get retryable() { return this.status >= 500 || this.status === 429; } }
type Decoder<T> = (v: unknown, path?: string) => T;
type Infer<D> = D extends Decoder<infer T> ? T : never;
class DecodeError extends TypeError { constructor(path: string, want: string, got: unknown) { super(`${path || "$"}: wanted ${want}, got ${got === null ? "null" : typeof got}`); } }
const str: Decoder<string> = (v, p = "") => { if (typeof v !== "string") throw new DecodeError(p, "string", v); return v; };
const num: Decoder<number> = (v, p = "") => { if (typeof v !== "number") throw new DecodeError(p, "number", v); return v; };
const bool: Decoder<boolean> = (v, p = "") => { if (typeof v === "boolean") return v; throw new DecodeError(p, "boolean", v); };
const arr = <T,>(d: Decoder<T>): Decoder<T[]> => (v, p = "") => { if (!Array.isArray(v)) throw new DecodeError(p, "array", v); return v.map((x, i) => d(x, `${p}[${i}]`)); };
const opt = <T,>(d: Decoder<T>): Decoder<T | undefined> => (v, p) => (v === undefined ? undefined : d(v, p));
const lit = <const L extends readonly (string | number | boolean)[]>(...ls: L): Decoder<L[number]> => (v, p = "") => { const m = ls.find((l) => l === v); if (m === undefined) throw new DecodeError(p, ls.join("|"), v); return m; };
type OptKeys<S> = { [K in keyof S]: undefined extends Infer<S[K]> ? K : never }[keyof S];
type Obj<S> = { [K in Exclude<keyof S, OptKeys<S>>]: Infer<S[K]> } & { [K in OptKeys<S>]?: Infer<S[K]> };
const obj = <S extends Record<string, Decoder<any>>>(s: S): Decoder<Obj<S>> => (v, p = "") => { if (typeof v !== "object" || v === null) throw new DecodeError(p, "object", v); const o = v as Record<string, unknown>; const out: Record<string, unknown> = {}; for (const k in s) { const r = s[k](o[k], `${p}.${k}`); if (r !== undefined) out[k] = r; } return out as Obj<S>; };
const union = <D extends readonly Decoder<any>[]>(...ds: D): Decoder<Infer<D[number]>> => (v, p) => { const errs: unknown[] = []; for (const d of ds) { try { return d(v, p); } catch (e) { errs.push(e); } } throw new AggregateError(errs); };
const user = obj({ id: num, name: str, role: lit("admin", "user"), tags: arr(str), nick: opt(str), ref: union(str, num) });
type User = Infer<typeof user>;
const u: User = { id: 1, name: "a", role: "user", tags: [], ref: 1 };
const u2: User = { id: 1, name: "a", role: "root", tags: [1], ref: true };
u.nick?.trim(); u.nick.trim(); u.role === "admin"; u.role === "x";

async function request<T>(url: string, { decode, query, ...init }: RequestInit & { decode: Decoder<T>; query?: Record<string, string | number | undefined> }): Promise<T> {
  const u = new URL(url, "http://x");
  for (const [k, v] of Object.entries(query ?? {})) if (v !== undefined) u.searchParams.set(k, String(v));
  const res = await fetch(u, { ...init, headers: { accept: "application/json", ...init.headers } });
  if (!res.ok) throw new HttpError(res.status, res.statusText, await res.text().catch(() => undefined));
  return decode(await res.json());
}
const api = { users: { list: (q: { page?: number } = {}) => request("/users", { decode: arr(user), query: q }), get: (id: number) => request(`/users/${id}`, { decode: user }), create: (b: Omit<User, "id">) => request("/users", { method: "POST", body: JSON.stringify(b), decode: user }) } };
api.users.list({ page: 1 }).then((us) => us.map((u) => u.name.length));
api.users.list({ page: "1" }); api.users.create({ name: "x" });
(async () => { try { await api.users.get(1); } catch (e) { if (HttpError.is(e) && e.retryable) return e.status; if (e instanceof DecodeError) return e.message; throw e; } })().then((r) => r?.toString());

type State = { tag: "idle" } | { tag: "loading"; id: number; since: number } | { tag: "ready"; user: User } | { tag: "failed"; error: string; tries: number };
type Ev = { type: "load"; id: number } | { type: "done"; user: User } | { type: "fail"; error: unknown } | { type: "reset" };
type Machine<S extends { tag: string }, E extends { type: string }> = { [T in S["tag"]]: { [K in E["type"]]?: (s: Extract<S, { tag: T }>, e: Extract<E, { type: K }>) => S } };
const machine: Machine<State, Ev> = {
  idle: { load: (_, e) => ({ tag: "loading", id: e.id, since: Date.now() }) },
  loading: { done: (_, e) => ({ tag: "ready", user: e.user }), fail: (s, e) => ({ tag: "failed", error: `${s.id}: ${e.error}`, tries: 1 }) },
  ready: { reset: () => ({ tag: "idle" }), load: (s, e) => (s.user.id === e.id ? s : { tag: "loading", id: e.id, since: 0 }) },
  failed: { load: (s, e) => (s.tries > 3 ? s : { tag: "loading", id: e.id, since: 0 }), reset: () => ({ tag: "idel" }) },
};
function step(s: State, e: Ev): State { const f = machine[s.tag][e.type] as ((s: State, e: Ev) => State) | undefined; return f?.(s, e) ?? s; }
const evs: Ev[] = [{ type: "load", id: 1 }, { type: "fail", error: 1 }, { type: "reset" }];
const end = evs.reduce(step, { tag: "idle" } as State); if (end.tag === "ready") end.user.name; else if (end.tag === "failed") end.tries++; else end.user;
const end2 = evs.reduce<State>(step, { tag: "idle" }); evs.reduce(step, { tag: "idle" });
function view(s: State) { switch (s.tag) { case "idle": return "…"; case "loading": return `loading ${s.id}`; case "ready": { const { user: { name, role } } = s; return role === "admin" ? name.toUpperCase() : name; } case "failed": return s.error; } }
view(end).length; const views = [end, end2].map(view).filter((v, i, a) => a.indexOf(v) === i);

interface Lens<S, A> { get(s: S): A; set(a: A, s: S): S; over(f: (a: A) => A): (s: S) => S; to<K extends keyof A>(k: K): Lens<S, A[K]> }
const lens = <S, A>(get: (s: S) => A, set: (a: A, s: S) => S): Lens<S, A> => ({ get, set, over: (f) => (s) => set(f(get(s)), s), to: (k) => lens((s) => get(s)[k], (v, s) => set({ ...get(s), [k]: v }, s)) });
const idLens = <S,>() => lens<S, S>((s) => s, (a) => a);
const nameL = idLens<{ user: { name: string; age: number }; n: number }>().to("user").to("name");
nameL.over((s) => s.toUpperCase())({ user: { name: "a", age: 1 }, n: 1 }).user.name.length; nameL.set(1, null!); nameL.get({ user: { name: "a" }, n: 1 }); idLens<{ a: number }>().to("b");
const pipe = <A, B, C>(f: (a: A) => B, g: (b: B) => C) => (a: A) => g(f(a)); pipe((s: string) => s.length, (n) => n.toFixed(1))("x").trim(); pipe((s: string) => s.length, (n) => n.trim());
const curry = <A, B, C>(f: (a: A, b: B) => C) => (a: A) => (b: B) => f(a, b); curry((a: number, b: string) => b.repeat(a))(2)("x").length; curry(Math.max)(1)(2).toFixed();
