// expect_compile_error: Type '{ kind: "a"; }' is not assignable to type '{ kind: "b"; }'
const boxed = { kind: "a" as const };
const other: { kind: "b" } = boxed;
