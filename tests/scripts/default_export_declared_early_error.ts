// expect_compile_error: Property 'nope' does not exist on type 'Shape'
export function read(s: Shape) { return s.nope; }
export default class Shape { size = 1; }
