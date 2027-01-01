// expect_compile_error: Argument of type '"x"' is not assignable to parameter of type 'number | undefined'.
function scaled(n = 1) {
  return n * 2;
}
scaled("x");
