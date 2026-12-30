// expect: 5:3
// NoInfer<U> is U once U is known, also between members of one literal.
function run<T, U>(o: { state: T; pick: (s: NoInfer<T>) => U; use: (u: NoInfer<U>) => number }) {
  return o.use(o.pick(o.state));
}
const a = run({ state: { n: 4 }, pick: s => s.n, use: u => Math.max(u, 5) });
function both<T>(first: T, second: (t: NoInfer<T>) => string) { return second(first); }
const label: NoInfer<string> = both(3, t => t.toFixed(0));
`${a}:${label}`;
