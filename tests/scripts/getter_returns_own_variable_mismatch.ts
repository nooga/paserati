// expect_compile_error: Type 'number' is not assignable to type 'string'
const node = { v: 1, get self() { return node; } };
const s: string = node.self.self.v;
s;
