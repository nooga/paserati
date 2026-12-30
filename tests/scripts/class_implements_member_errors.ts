// expect_compile_error: Property 'n' in type 'A' is not assignable to the same property in base type 'I'.
interface I {
  n: number;
}
class A implements I {
  n = "a";
}
new A();
