// Integer-indexed exotic object internals: [[Get]] runs own accessors and
// never reads the prototype for a numeric key, [[DefineOwnProperty]] and
// Reflect.set convert observably, [[HasProperty]] consults the parent's
// [[HasProperty]], and Float16/Uint8Clamped round to nearest, ties to even.
const out: any[] = [];
const s: any = new Float64Array(2);
Object.defineProperty(s, "g", { get() { throw new Error("getter"); } });
try { s.g; } catch (e: any) { out.push(e.message); }
out.push(s[1.5], s["-0"], s[-1]);
try { Object.defineProperty(s, "0", { value: { valueOf() { throw new Error("def"); } } }); } catch (e: any) { out.push(e.message); }
const r = new Int32Array(10);
let calls = 0;
out.push(Reflect.set(Object.create(r), "100", { valueOf() { calls++; return 1; } }, r), calls);
const p = new Proxy(Float64Array.prototype, { has() { throw new Error("has"); } });
Object.setPrototypeOf(s, p);
try { Reflect.has(s, "foo"); } catch (e: any) { out.push(e.message); }
out.push(Reflect.has(s, "0"), Reflect.has(s, "5"));
const sym = Symbol();
Object.defineProperty(s, sym, { value: 1 });
out.push(Object.prototype.hasOwnProperty.call(s, sym));
const h = new Float16Array(1);
h[0] = 2.980232238769532e-8;
out.push(h[0]);
const c = new Uint8ClampedArray(3);
c[0] = 2.5; c[1] = 3.5; c[2] = NaN;
out.push(c.join("-"));
out.join("|");
// expect: getter||||def|true|1|has|true|false|true|5.960464477539063e-8|2-4-0
