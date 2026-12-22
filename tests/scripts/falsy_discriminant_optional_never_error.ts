// expect_compile_error: Type 'undefined' is not assignable to type 'string'
type Result = { value: string; err?: never } | { value?: never; err: { message: string } };
function read(r: Result): string {
  if (!r.err) return r.value;
  return r.value;
}
read({ value: "ok" });
