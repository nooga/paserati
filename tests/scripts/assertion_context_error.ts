// The target types the arrow's parameter, so its return type is known to differ.
// expect_compile_error: Conversion of type '(v: string) => number' to type '(x: string) => string' may be a mistake
const f = (v => v.length) as (x: string) => string;
f;
