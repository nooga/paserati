// expect_compile_error: A spread argument must either have a tuple type or be passed to a rest parameter
function add(a: number, b: number) { return a + b; }
const list = [1, 2];
add(...list);
