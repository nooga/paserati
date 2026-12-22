// expect_compile_error: Function lacks ending return statement
function show(v: number | string | (() => void)): string {
  switch (typeof v) {
    case "number": return "n";
    case "string": return v;
  }
}
show(1);
