// form validation, i18n, template engine, config, retries
export {};
type Rule<T> = (v: T) => string | undefined;
type Rules<T> = { [K in keyof T]?: Rule<T[K]> | Rule<T[K]>[] };
type Errors<T> = Partial<Record<keyof T, string>>;
const required: Rule<unknown> = (v) => (v === "" || v == null ? "required" : undefined);
const min = (n: number): Rule<number> => (v) => (v < n ? `must be at least ${n}` : undefined);
const matches = (re: RegExp, msg = "invalid"): Rule<string> => (v) => (re.test(v) ? undefined : msg);
function validate<T extends object>(v: T, rules: Rules<T>): Errors<T> {
  const errs: Errors<T> = {};
  for (const k in rules) {
    const r = rules[k];
    if (!r) continue;
    for (const f of Array.isArray(r) ? r : [r]) { const e = f(v[k]); if (e) { errs[k] = e; break; } }
  }
  return errs;
}
const form = { name: "", age: 3, email: "x", tags: [] as string[] };
const errs = validate(form, { name: required, age: [required, min(18)], email: [matches(/@/)], tags: (t) => (t.length > 3 ? "too many" : undefined) });
errs.age?.length;
errs.agee;
validate(form, { age: matches(/x/) });
Object.values(errs).some(Boolean) ? "bad" : "ok";

const en = { hello: "Hello {name}", items: (n: number) => (n === 1 ? "1 item" : `${n} items`), nested: { bye: "Bye" } } as const;
type Dict = typeof en;
type Loose<T> = { [K in keyof T]: T[K] extends string ? string : T[K] extends (...a: infer A) => string ? (...a: A) => string : Loose<T[K]> };
const de: Loose<Dict> = { hello: "Hallo {name}", items: (n) => `${n} Artikel`, nested: { bye: "Tschüss" } };
const fr: Loose<Dict> = { hello: "Bonjour", items: (n) => `${n}`, nested: { bye: "" } };
const dicts = { en, de } satisfies Record<string, Loose<Dict>>;
let lang: keyof typeof dicts = "en";
const t = (k: "hello", vars: Record<string, string | number>) => dicts[lang][k].replace(/\{(\w+)\}/g, (m, v) => String(vars[v] ?? m));
t("hello", { name: "x" });
lang = "es";

type Node_ = { type: "text"; value: string } | { type: "var"; path: string[]; filters: string[] } | { type: "if"; cond: string[]; then: Node_[]; else?: Node_[] } | { type: "each"; list: string[]; as: string; body: Node_[] };
function parse(src: string): Node_[] {
  const re = /\{\{\s*(.*?)\s*\}\}/g;
  const root: Node_[] = [];
  const stack: { node: Extract<Node_, { type: "if" | "each" }>; into: Node_[] }[] = [];
  let out = root, last = 0, m: RegExpExecArray | null;
  while ((m = re.exec(src))) {
    if (m.index > last) out.push({ type: "text", value: src.slice(last, m.index) });
    last = re.lastIndex;
    const [word, ...rest] = m[1].split(/\s+/);
    switch (word) {
      case "#if": { const node: Node_ = { type: "if", cond: rest[0].split("."), then: [] }; out.push(node); stack.push({ node, into: out }); out = node.then; break; }
      case "#each": { const node = { type: "each" as const, list: rest[0].split("."), as: rest[2] ?? "it", body: [] as Node_[] }; out.push(node); stack.push({ node, into: out }); out = node.body; break; }
      case "else": { const top = stack.at(-1); if (top?.node.type !== "if") throw new SyntaxError("else"); out = top.node.else = []; break; }
      case "/if": case "/each": { const top = stack.pop(); if (!top || `/${top.node.type}` !== word) throw new SyntaxError(word); out = top.into; break; }
      default: { const [path, ...filters] = m[1].split("|").map((s) => s.trim()); out.push({ type: "var", path: path.split("."), filters }); }
    }
  }
  if (last < src.length) out.push({ type: "text", value: src.slice(last) });
  return root;
}
const filters: Record<string, (v: unknown) => string> = { upper: (v) => String(v).toUpperCase(), json: JSON.stringify, trim: (v) => `${v}`.trim() };
const get = (o: unknown, path: string[]): unknown => path.reduce<any>((v, k) => v?.[k], o);
function render(ns: Node_[], data: Record<string, unknown>): string {
  return ns.map((n) => {
    switch (n.type) {
      case "text": return n.value;
      case "var": return n.filters.reduce((v, f) => filters[f]?.(v) ?? v, get(data, n.path) as string);
      case "if": return render(get(data, n.cond) ? n.then : n.else ?? [], data);
      case "each": { const xs = get(data, n.list); return Array.isArray(xs) ? xs.map((x, i) => render(n.body, { ...data, [n.as]: x, index: i })).join("") : ""; }
      default: { const never: never = n; return never; }
    }
  }).join("");
}
render(parse("{{#if a}}x{{/if}}"), { a: 1 }).length;
render(parse(1), {});
render([{ type: "text", valu: "x" }], {});

interface RetryOptions { tries?: number; backoff?: (n: number) => number; signal?: AbortSignal; retryIf?: (e: unknown) => boolean }
const defaults = { tries: 3, backoff: (n: number) => 2 ** n * 100, retryIf: () => true } satisfies RetryOptions;
async function retry<T>(f: (attempt: number) => Promise<T>, opts: RetryOptions = {}): Promise<T> {
  const { tries, backoff, retryIf, signal } = { ...defaults, ...opts };
  let err: unknown;
  for (let i = 1; i <= tries; i++) {
    signal?.throwIfAborted();
    try { return await f(i); }
    catch (e) { err = e; if (!retryIf(e) || i === tries) break; await new Promise<void>((r) => setTimeout(r, backoff(i))); }
  }
  throw err instanceof Error ? err : new Error(String(err), { cause: err });
}
retry(async (n) => (n > 1 ? "ok" : Promise.reject(new Error("no")))).then((s) => s.toUpperCase());
retry(async () => 1, { tries: "3" });
const env = (k: string, d?: string) => { const v = ({} as Record<string, string | undefined>)[k] ?? d; if (v === undefined) throw new Error(k); return v; };
const config = Object.freeze({ port: Number(env("PORT", "80")), host: env("HOST"), tls: env("TLS", "0") === "1", level: env("LEVEL", "info") as "info" | "debug" });
type DeepReadonly<T> = T extends (infer U)[] ? readonly DeepReadonly<U>[] : T extends object ? { readonly [K in keyof T]: DeepReadonly<T[K]> } : T;
const frozen: DeepReadonly<{ a: { b: number[] }; c: { d: string }[] }> = { a: { b: [1] }, c: [{ d: "x" }] };
frozen.a.b.push(1);
frozen.c[0].d = "y";
frozen.c.map((x) => x.d.length);
