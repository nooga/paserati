// expect_compile_error: Property 'nope' does not exist on type 'number'
function run<T, U>(o: { state: T; pick: (s: T) => U; use: (u: NoInfer<U>) => void }) {}
run({ state: { n: 4 }, pick: s => s.n, use: u => { u.nope; } });
