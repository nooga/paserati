// The methods of console.
console.time();
console.timeLog(undefined, "x");
console.timeEnd();
console.assert(1 > 2, "no", 3);
console.assert(true, "hidden");
console.dir({ a: 1 }, { depth: 1 });
console.table([{ a: 1 }]);
console.count();
console.dirxml(1, 2);
const u: undefined = console.log("v");
console.table([1], [2]);
console.assert("x");
console.time(3);
console.nope();
