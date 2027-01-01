function fn1(n: number) { if (n === 0) { return 3; } else { return fn1(n - 1); } }
const a: {z: 1} = fn1(1);
function fn2(n: number) { return fn2(n); }
const b: {z: 1} = fn2(1);
const fn3 = (n: number) => { return fn3(n); };
const c: {z: 1} = fn3(1);
const fn4 = function inner(n: number) { if (n) return inner(n); return "x"; };
const d: {z: 1} = fn4(1);
async function fn5(n: number) { if (n) return await fn5(n); return "x"; }
const e: {z: 1} = fn5(1);
function outer(n: number) { function outer(m: number) { return m; } return outer(n); }
const f: {z: 1} = outer(1);
function g(n: number): number { const q = (k: number) => { return g(k); }; return q(n); }
