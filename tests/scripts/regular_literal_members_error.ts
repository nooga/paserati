// expect_compile_error: Type '"b"' is not assignable to type '"a"'
const boxed = { kind: "a" as const };
boxed.kind = "b";
