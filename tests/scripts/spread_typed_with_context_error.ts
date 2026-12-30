// expect_compile_error: Type '3' is not assignable to type '1'
interface Point { x: 1; y: string }
const some: { y: string } = { y: "a" };
const q: Point = { ...some, x: 3 };
