// skip-typecheck
// expect: [1,2]|3
const o = { *[Symbol.iterator]() { yield 1; yield 2; } };
function sum(a, b) { return a + b; }
JSON.stringify([...o]) + "|" + sum(...o);
