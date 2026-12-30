// An override of a member returning `this` must return `this` too: the
// interface may itself be extended.
// expect_compile_error: Interface 'Bad' incorrectly extends interface 'Base'.
interface Base {
  same(): this;
  keys: keyof this;
}
interface Good extends Base {
  same(): this;
  keys: "same";
}
interface Bad extends Base {
  same(): Bad;
}
