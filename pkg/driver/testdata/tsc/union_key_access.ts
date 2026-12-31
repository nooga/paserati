// A key that may be one of several names reads a union and writes an intersection.
const o = { a: 1, b: "x" }; declare const k: "a" | "b";
o[k].nope;
const n: number = o[k];
const m: number | string = o[k];
interface I { a: number; b: string; c?: boolean } declare const i: I; declare const ik: keyof I;
i[ik].nope; const j: string = i[ik];
for (const key of Object.keys(i) as (keyof I)[]) { const v: number = i[key]; }
o[k] = 1; o[k] = true;
function pick<T, K extends keyof T>(t: T, k: K): T[K] { return t[k]; } pick(i, ik).nope;
const tup: [number, string] = [1, "a"]; declare const ti: 0 | 1; tup[ti].nope;
