// `this` fits a constraint that names its own interface; one missing the
// constraint's members does not, though it is only known by its interface.
// expect_compile_error: Type 'Bad<T>' does not satisfy the constraint
interface Holder<T extends Good<any>> {
  inner: T;
}
interface Good<T> {
  value: T;
  key(): keyof this;
  hold(): Holder<this>;
}
interface Bad<T> {
  inner: T;
  hold(): Holder<this>;
}
