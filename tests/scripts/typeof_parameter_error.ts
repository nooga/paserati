// expect_compile_error: Type 'string' is not assignable to type 'number'
declare function same(a: number, b: typeof a): typeof a;
type R = (x: number) => typeof x;
const f: R = (x) => "s";
f(1);
