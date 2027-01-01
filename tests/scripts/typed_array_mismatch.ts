// expect_compile_error: Type 'number' is not assignable to type 'string'.
const first: string = new Uint8Array([1, 2]).reduce((a, b) => a + b);
