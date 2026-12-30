// expect_compile_error: Type 'boolean' is not assignable to type 'string | number'.
interface Size {
  get value(): number;
  set value(v: number | string);
}
function f(s: Size) {
  s.value = "1";
  s.value = true;
}
