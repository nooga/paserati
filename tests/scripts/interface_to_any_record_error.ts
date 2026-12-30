// expect_compile_error: Type 'User' is not assignable to type
interface User { id: number }
declare const u: User;
const a: { [key: string]: number } = u;
