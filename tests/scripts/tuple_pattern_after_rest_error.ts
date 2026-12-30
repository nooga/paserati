// expect_compile_error: Type '2' is not assignable to type '3'
type Last<T extends any[]> = T extends [...any[], infer L] ? L : never;
const last: Last<[1, 2, 3]> = 2;
