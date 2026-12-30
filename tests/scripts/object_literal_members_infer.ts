// expect: 5
// What one member of a literal infers types the parameters of the next ones.
function run<T, U>(o: { state: T; pick: (s: T) => U; use: (u: U) => number }) { return o.use(o.pick(o.state)); }
run({ state: { n: 4 }, pick: s => s.n, use: u => Math.max(u, 5) });
