// expect_compile_error: The 'this' context of type 'void' is not assignable
declare const f: ((this: { n: number }) => number) | undefined;
f!();
