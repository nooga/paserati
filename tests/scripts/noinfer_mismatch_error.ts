// expect_compile_error: Type 'string' is not assignable to type 'number'
const b: NoInfer<number> = "s";
