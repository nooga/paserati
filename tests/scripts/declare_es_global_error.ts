// expect_compile_error: Subsequent variable declarations must have the same type.
declare var Math: { log(msg?: any): void };
Math.log("hi");
