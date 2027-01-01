const u = new Uint8Array([1, 2]);
const a: 5 = u.reduce((x, y) => x + y); const b: 5 = u.reduce((x, y) => x + y, 0); const c: 5 = u.reduce((x, y) => x + String(y), "");
const d: 5 = u.reduce<string[]>((x, y) => [...x, y.toFixed()], []);
u.sort((p, q) => p - q); u.sort((p, q) => p.zz); u.map(v => "x"); u.map((v, i, all) => all.length + i); u.forEach(v => { v.zz; });
Uint8Array.from([1, 2], v => v * 2); Uint8Array.from("abc", ch => ch.charCodeAt(0)); Uint8Array.from("abc", ch => ch.zz); Uint8Array.from(["a"]); Uint8Array.from(new Set([1])); Uint8Array.from({ length: 2 }, (_, i) => i);
isNaN("a"); isFinite("a"); Number.isNaN("a"); Number.isInteger(undefined); Symbol.keyFor("a"); Symbol.keyFor(Symbol.for("a"));
const e: Uint8Array = Uint8Array.from([1]); const f: number[] = Array.from(u); const g = [...u].map(x => x.zz); const h: ArrayLike<number> = u;
function sum(xs: Float32Array | Uint8Array) { return xs.length; } sum(u); sum(new Float32Array(2).map(Math.sqrt));
