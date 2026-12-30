// expect_compile_error: Type 'string' is not assignable to type 'number'.
const f = (...[a, b]: [number, string]) => {
  const n: number = b;
  return n;
};
f(1, "x");
