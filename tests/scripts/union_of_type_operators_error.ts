// expect_compile_error: is not assignable to type
type Pair = Later<string> | Later<number>;
type Later<T> = { v: T };
const c: Pair = { v: true };
