// expect_compile_error: Type 'string' is not assignable to type 'number'.
for (var key in { a: 1 }) {
  const n: number = key;
}
