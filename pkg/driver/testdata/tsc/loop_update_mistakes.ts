type N = { v: number; next: N | null };
declare const head: N | null;
declare const first: N;
declare function read(): string | null;
declare function cond(): boolean;
let line: string | null;
while (true) { line = read(); if (cond()) break; }
line.trim();
let l2: string | null = null;
for (;;) { if (cond()) break; l2 = read(); if (l2) break; }
l2.trim();
for (let n: N | null = first; ; n = n.next) { n.v; if (cond()) break; }
for (let n = head; n; n = n.next) { if (n.v > 1) { n = null; continue; } n.v.toFixed(); }
for (let n = head; n; n = n.next) { n = n.next; }
for (let n = head; n || cond(); n = n.next) { }
for (let n = head; cond(); n = n.next) { if (!n) continue; n.v; }
outer: for (let n = head; n; n = n.next) { for (let i = 0; i < 3; i++) { if (i === n.v) { n = n.next; continue outer; } } }
let k: string | undefined; do { k = read() ?? undefined; if (!k) continue; k.trim(); } while (k.length);
declare const box: { cur: N | null };

for (let n = head; n; n = n.next) { const n = "a"; n.trim(); }
for (let n = head; n; n = n.nxt) { }
for (let i = 0, n = head; i < 3; i++, n = n.next) { n; }
function g() {
  let x: N | null = null;
  while (true) { try { if (cond()) break; x = first; if (x.v) break; } finally { cond(); } }
  x.v;
  let y: N | null = first;
  while (cond()) { if (y.v) { y = null; if (cond()) continue; break; } y.v; }
}
