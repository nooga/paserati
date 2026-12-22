// expect_compile_error: Cannot assign to 'f' because it is a function.
// The target is refused before the value's type is looked at.
function f<T>(a: T) {}
f = 1;
