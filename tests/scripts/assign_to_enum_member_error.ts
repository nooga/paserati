// expect_compile_error: Cannot assign to 'A' because it is a read-only property.
enum E {
  A,
}
E.A = null;
