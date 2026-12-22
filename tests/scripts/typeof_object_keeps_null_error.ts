// expect_compile_error: 'x' is possibly 'null'.
function f(x: { a: number } | null) {
  if (typeof x === "object") return x.a;
}
f(null);
