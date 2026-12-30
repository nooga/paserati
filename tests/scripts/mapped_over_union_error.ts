// expect_compile_error: Property 'extra' does not exist on type
interface A { type: 1; name: string }
interface B { type: 2; name: string; extra: number }
function extra(value: Partial<A | B>) { return value.extra; }
