type N = { v: number; next: N | null };
declare const head: N | null;
declare const first: N;
declare function read(): string | null;
declare function cond(): boolean;
// break leaves what it was reached with
let line: string | null;
while (true) { line = read(); if (line !== null) break; }
line.trim();
let l2: string | null = null;
for (;;) { l2 = read(); if (l2) break; }
l2.trim();
// no condition, never null
for (let n: N | null = first; ; n = n.next ?? first) { n.v; if (cond()) break; }
// continue in the middle
for (let n = head; n; n = n.next) { if (n.v > 1) { continue; } else if (n.v < 0) { break; } n.v.toFixed(); }
// assigned in the body, then the update
for (let n = head; n; n = n.next) { if (!n.next) { n = first; continue; } n = n.next; }
// labelled continue
outer: for (let n = head; n; n = n.next) { for (let i = 0; i < 3; i++) { if (i === n.v) continue outer; } }
// do while
let q: N | null; do { q = first; } while (q.v > 1);
let k: string | undefined; do { k = read() ?? undefined; if (!k) continue; k.trim(); } while (!k);
k.trim();
// member chains
declare const box: { cur: N | null };
for (; box.cur; box.cur = box.cur.next) { box.cur.v; }
for (let p = box; p.cur; p.cur = p.cur.next) { if (p.cur.v) continue; p.cur.v; }
function f(root: N | null) { let best: N | null = null; for (let n = root; n; n = n.next) { if (!best || n.v > best.v) best = n; } return best ? best.v : 0; }
function g(xs: (N | undefined)[]) { for (let i = 0, x = xs[0]; i < xs.length && x; x = xs[++i]) { x.v.toFixed(); } }
function sw(r: N | null) { for (let n = r; n; n = n.next) { switch (n.v) { case 1: continue; case 2: break; default: n.v; } n.v; } }
function tr(r: N | null) { for (let n = r; n; n = n.next) { try { n.v; if (n.v) continue; } catch { continue; } finally { n.v; } } }
for (let n = head; n; n = n.next) n.v.toFixed();
for (let n: N | null = head; n !== null; n = n.next) { if (n.v > 1) continue; n.v.toFixed(); }
let c = head; while (c) { c.v.toFixed(); c = c.next; }
let d = head; do { d = d ? d.next : null; } while (d);
for (let n = maybe(); n != null; n = n.next ?? undefined) n.v;
for (let i = 0, n = head; n && i < 3; i++, n = n.next) n.v;
for (let n = head; ; n = n.next) { if (!n) break; n.v; }
declare function maybe(): N | undefined;
function leave(): N | null {
  let n: N | null = first;
  for (;;) {
    if (n.v) { n = null; break; } else if (n.v > 2) { n = null; return n; }
    n.v;
  }
  return n;
}
function unique(used: Set<string>, make: () => string) {
  let id: string | undefined;
  do { id = make(); } while (used.has(id));
  return id.length;
}
function cleanup() {
  let x: N | null = null;
  while (true) { try { x = first; break; } finally { x = null; } }
  return x;
}
