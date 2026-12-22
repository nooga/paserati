// Two type parameters compare only when one extends the other.
// expect_compile_error: This comparison appears to be unintentional because the types 'T' and 'U' have no overlap.
function same<T, U>(t: T, u: U): boolean {
  return t === u;
}
same(1, 2);
