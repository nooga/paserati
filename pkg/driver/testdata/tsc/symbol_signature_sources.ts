// Only symbol keys count against a symbol signature.
declare const k: string;
const o = { [k]: 1 };
const a: { [s: symbol]: string } = o;
const it: { [s: symbol]: () => Iterator<number> } = { [Symbol.iterator]: () => [1][Symbol.iterator]() };
const arr: { [s: symbol]: any } = [1];
