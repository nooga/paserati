// skip-typecheck
// expect: r2,r3,2
const o = { m(...a) { return "r" + a.length; } };
function mk() { return [1, 2]; }
function f() { return o.m(...mk()); }
function g() { return o.m(0, ...mk()); }
function h() { return Math.max(...mk()); }
[f(), g(), h()].join();
