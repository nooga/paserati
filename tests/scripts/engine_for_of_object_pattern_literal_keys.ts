// skip-typecheck
// expect: 1:2,3:4,5:6
const out = [];
for (const { 0: k, 1: v } of new Map([[1, 2]])) out.push(k + ":" + v);
for (const { 0: k, "1": v } of [[3, 4]]) out.push(k + ":" + v);
let a, b;
for ({ 0: a, 1: b } of new Set([[5, 6]])) out.push(a + ":" + b);
out.join();
