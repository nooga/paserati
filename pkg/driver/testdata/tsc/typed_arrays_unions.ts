declare const xs: Float32Array | Float64Array;
xs.map(v => v * 2); xs.reduce((a, b) => a + b, 0); xs.set([1]);
const t: Uint8Array = new Uint8Array(4).fill(1); t.subarray(1).set(t.slice(2));
const hex = Array.from(t, b => b.toString(16).padStart(2, "0")).join("");
const m = new Map<string, Uint8Array>([["a", t]]); m.get("a")!.reduce((s, b) => (s << 8) | b, 0).toFixed();
class Buf extends Uint8Array { foo() { return this.reduce((a, b) => a + b); } } new Buf(3).foo().toFixed();
