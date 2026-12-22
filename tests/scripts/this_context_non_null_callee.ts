// `o.f!()` and `(o.f!)()` pass o as `this`, like `o.f()`.
// expect: 14
function get(this: { n: number }) { return this.n; }
const o: { n: number; f?: (this: { n: number }) => number } = { n: 2 };
o.f = get;
const m = { n: 4, f() { return this.n; } };
o.f() + o.f!() + (o.f!)() + (m.f as () => number)() + m["f"]!();
