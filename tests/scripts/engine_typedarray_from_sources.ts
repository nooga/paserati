// skip-typecheck
// expect: 2|3|1,2|5|7,0|2,4|1|1,2,44|false
[
  Uint8Array.from(new Uint8Array([1, 2])).length,
  Int16Array.from(new Set([3])).join(),
  Uint8Array.from("12").join(),
  Uint8Array.from((function* () { yield 5; })()).join(),
  Uint8Array.from({ length: 2, 0: 7 }).join(),
  Float32Array.from([1, 2], (x) => x * 2).join(),
  BigInt64Array.from([1n]).join(),
  Uint8Array.of(1, 2, 300).join(),
  Uint8Array.hasOwnProperty("from"),
].join("|");
