// expect: TypeError TypeError TypeError true
// A method has no [[Construct]], so IsConstructor is false for it everywhere:
// %TypedArray%.from/of and Reflect.construct must reject it with a TypeError.
const m: any = { m() {} }.m;
function kind(f: () => void): string {
  try { f(); return "none"; } catch (e: any) { return e.constructor.name; }
}
const TA: any = Object.getPrototypeOf(Int8Array);
const a = kind(() => TA.from.call(m, []));
const b = kind(() => TA.of.call(m, 1));
const c = kind(() => Reflect.construct(function () {}, [], m));
const d = Reflect.construct(function () {}, [], function () {}) instanceof Object;
`${a} ${b} ${c} ${d}`;
