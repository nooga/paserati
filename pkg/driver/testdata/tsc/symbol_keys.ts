// Members named by symbols against symbol signatures and mapped types.
const A = Symbol("A");
const o = { [A]: 1 };
const n1: number = o;
const i1: { [k: symbol]: number } = o;
const i2: { [k: symbol]: string } = o;
const m1: { [P in symbol]: number } = o;
const m2: { [P in symbol]: string } = o;
declare const m3: { [P in symbol]: string };
const m5: number = m3;
