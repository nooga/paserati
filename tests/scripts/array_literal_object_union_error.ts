// expect_compile_error: Type 'number' is not assignable to type 'string'
// No other member of the union takes an array: the elements must fit.
const a: string | string[] = [1];
a;
