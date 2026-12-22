// expect_compile_error: Argument of type 'string' is not assignable to parameter of type 'number'
const add = (a: number, b: number) => a + b;
const f: (a: number, b: string) => number = (...p) => add(...p);
f(1, "a");
