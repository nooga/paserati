// TextEncoder and TextDecoder convert their arguments as WebIDL says (#821).
// The expected value is what Node prints.
// skip-typecheck
// expect: 120,121 |  | 110,117,108,108 | 49,50 | 49,44,50 | 239,191,189 | 240,159,152,128 | 98 | 102,110 | 115,116,114,105,110,103 | TypeError | threw 5 | TypeError | 0 | 3/3:97,98,99,0 | 2/2:97,98 | 4/9:195,169,226,130,172,240,159,152,128 | 2/5:195,169,226,130,172,0,0,0 | 1/2:195,169,0,0 | 3/5:97,239,191,189,98 | 1/1:97,0,0 | 0/0:0 | 0,0,104,101,0 | TypeError | TypeError | TypeError | TypeError | TypeError | TypeError | 2 | utf-8 | TypeError | threw 6 | TypeError | TypeError | TypeError | TypeError | TypeError | ok | 2
const e = new TextEncoder(), d = new TextDecoder(), out = [];
const log = f => { try { out.push(f()); } catch (x) { out.push(x && x.name ? x.name : "threw " + x); } };
for (const v of [{ toString() { return "xy"; } }, undefined, null, 12, [1, 2], "\uD800", "\u{1F600}",
  Object.assign(new String("a"), { toString: () => "b" }), Object.assign(() => {}, { toString: () => "fn" }),
  { [Symbol.toPrimitive]: hint => hint }, Symbol("s"), { toString() { throw 5; } }, Object.create(null)]) {
  log(() => e.encode(v).join());
}
log(() => e.encode().length);
const into = (s, n) => log(() => { const u = new Uint8Array(n), r = e.encodeInto(s, u); return r.read + "/" + r.written + ":" + u.join(); });
into("abc", 4); into("abc", 2); into("\u00e9\u20ac\u{1F600}", 9); into("\u00e9\u20ac\u{1F600}", 8); into("\u00e9\u20ac", 4); into("a\uD800b", 5); into("a\uD800b", 3); into("", 1);
log(() => { const b = new Uint8Array(5); e.encodeInto("hey", b.subarray(2, 4)); return b.join(); });
for (const bad of [undefined, {}, new ArrayBuffer(3), new Uint16Array(2), new Uint8ClampedArray(2)]) log(() => e.encodeInto("a", bad));
log(() => e.encodeInto("a")); log(() => e.encodeInto.length);
log(() => new TextDecoder({ toString() { return "utf-8"; } }).encoding); log(() => new TextDecoder(Symbol("s"))); log(() => new TextDecoder({ toString() { throw 6; } }));
for (const bad of ["abc", 1, {}, null, { toString() { return "x"; } }]) log(() => d.decode(bad));
log(() => d.decode(e.encode("ok").buffer)); log(() => d.decode(new SharedArrayBuffer(2)).length);
out.join(" | ");
