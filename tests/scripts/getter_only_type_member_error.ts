// expect_compile_error: Cannot assign to 'value' because it is a read-only property.
type Size = { get value(): number };
function f(s: Size) {
  s.value = 1;
}
