// A generic alias of a union, instantiated by the return type of a call.
type R<T> = { ok: true; v: T } | { ok: false; e: Error };
declare function one<T>(t: T): R<T>;
declare function arr<T>(t: T): R<T>[];
declare function tup<T, U>(t: T, u: U): [R<T>, R<U>];
declare function pro<T>(t: T): Promise<R<T>>;
declare function map<T extends object>(t: T): { [K in keyof T]: R<T[K]> };
declare function rec<T>(t: T): Record<string, R<T>>;
declare function opt<T>(t: T): R<T> | undefined;
declare function cb<T>(t: T, f: (r: R<T>) => void): void;

const a = one(1);
if (a.ok) a.v.toFixed(); else a.e.message;
if (a.ok) a.v.trim(); else a.v;
a.v;
a.e;

const b = arr(1);
for (const r of b) if (r.ok) r.v.toFixed(); else r.e.message;
for (const r of b) r.v;
const bs: number[] = b.filter(r => r.ok).map(r => r.v);
const wrong: string[] = b.filter(r => r.ok).map(r => r.v);

const [c, d] = tup(1, "a");
if (c.ok) c.v.toFixed();
if (d.ok) d.v.trim();
if (d.ok) d.v.toFixed();
c.v;

async function f() {
  const p = await pro(1);
  if (p.ok) p.v.toFixed(); else p.e.message;
  p.v;
}

const m = map({ x: 1, y: "a" });
if (m.x.ok) m.x.v.toFixed();
if (m.y.ok) m.y.v.trim();
if (m.y.ok) m.y.v.toFixed();
m.x.v;

const e = rec(1).foo;
if (e.ok) e.v.toFixed(); else e.v;
const g = opt(1);
if (g?.ok) g.v.toFixed();
g.ok;
g?.v;
cb(1, r => { if (r.ok) r.v.toFixed(); else r.e.message; });
cb(1, r => r.v);
const n: number = a;
export {};
