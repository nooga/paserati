// An arrow function is not an operand of await or a binary operator
// no-typecheck
// expect_compile_error: Malformed arrow function parameter list

await async () => 0;
