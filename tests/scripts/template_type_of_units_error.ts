// expect_compile_error: Type '"cow"' is not assignable to type '"cat" | "dog"'
enum Kind { cat = "cat", dog = "dog" }
const kind: `${Kind}` = "cow";
