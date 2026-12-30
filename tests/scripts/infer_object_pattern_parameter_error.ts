// expect_compile_error: Type '0' is not assignable to type '1'
type Hold<T, X> = T extends { a: infer U; b: X } ? U : 0;
declare const zero: Hold<{ a: 1; b: 2 }, 3>;
const one: 1 = zero;
