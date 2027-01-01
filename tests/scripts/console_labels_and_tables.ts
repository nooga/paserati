// The labels of console's methods are optional, and what they print needs none.
// expect: done
console.table([{ a: 1, b: 2 }]);
console.dir({ a: 1 }, { depth: 1 });
console.assert(1 < 2, "not printed");
console.count();
console.countReset();
console.time();
console.timeLog(undefined, "x");
console.timeEnd();
console.group();
console.groupEnd();
const result: void = console.log("x");
result === undefined ? "done" : "no";
