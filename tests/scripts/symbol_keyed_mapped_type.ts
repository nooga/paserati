// `{ [P in symbol]: X }` takes any object, like a symbol index signature.
// expect: 1
const key = Symbol("key");
const o = { [key]: 1 };
const m: { [P in symbol]: number } = o;
// @ts-expect-error
const n: number = m;
o[key];
