// A name the constraint does not have is no key of the type parameter.
// expect_compile_error: is not assignable to type 'keyof T'.
interface Sized {
  size: number;
}
function f<T extends Sized>(t: T): void {
  const ok: keyof T = "size";
  const bad: keyof T = "name";
}
