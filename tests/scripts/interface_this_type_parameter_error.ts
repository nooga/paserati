// Read from a type parameter, `this` is the type parameter: returning it
// fits T, but the constraint itself does not.
// expect_compile_error: Type 'Base' is not assignable to type 'T'.
interface Base {
  same(): this;
  plain(): Base;
}
function good<T extends Base>(t: T): T {
  return t.same();
}
function bad<T extends Base>(t: T): T {
  return t.plain();
}
