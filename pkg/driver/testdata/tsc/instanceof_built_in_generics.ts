function f(y: Promise<number> | number, z: Map<string, number> | number[], w: Set<number> | string, d: Date | number, e: Uint8Array | string, g: (() => Promise<number> | number), h: Promise<number> | undefined, p: PromiseLike<number> | number) {
  if (y instanceof Promise) y.then(v => v.foo); else y.toFixed().foo;
  if (z instanceof Map) z.get("a")!.foo; else z.push("a");
  if (w instanceof Set) w.has("a"); else w.foo;
  if (d instanceof Date) d.foo; else d.foo;
  if (e instanceof Uint8Array) e.foo; else e.foo;
  const r = g(); if (!(r instanceof Promise)) { r.toFixed(); return r.foo; } r.then(v => v.foo);
  if (h instanceof Promise) h.then(v => v.foo); else { const n: null = h; }
  if (p instanceof Promise) p.then(v => v.foo); else { const n: null = p; }
}
