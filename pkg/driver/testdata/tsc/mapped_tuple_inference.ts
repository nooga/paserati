// Inferring through { [K in keyof T & X]: … }.
interface CO { a?: boolean; b?: boolean; c?: boolean }
type Keep<T extends string[]> = { [K in keyof T]: T[K] };
declare function t4<T extends Record<string, string[]>>(obj: { [K in keyof T & keyof CO]: { d: Keep<T[K]> } }): T;
const r4 = t4({ a: { d: ["foo"] }, b: { d: ["baz"] } }); const n: null = r4;
declare function t5<T extends Record<string, string[]>>(obj: { [K in keyof T & keyof CO]: { d: T[K] } }): T;
const r5 = t5({ a: { d: ["foo"] }, b: { d: ["baz"] } }); const m: null = r5;
