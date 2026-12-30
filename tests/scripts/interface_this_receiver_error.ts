// `this` is the receiver, not an interface that extends it: used on the base
// itself, a member returning `this` has no member of the derived one.
// expect_compile_error: Property 'extra' does not exist on type 'Base<number>'.
interface Wrap<T> {
  inner: T;
}
interface Base<T> {
  value: T;
  same(): this;
  wrap(): Wrap<this>;
}
interface Der<T> extends Base<T> {
  extra: string;
}
declare const d: Der<number>;
declare const b: Base<number>;
const ok: string = d.wrap().inner.same().extra;
b.wrap().inner.same().extra;
