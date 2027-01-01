const sym: unique symbol = Symbol();
type D1<T> = { [K in keyof T]: T[K] | 5 };
declare const a: D1<{ [n: string]: string }>;
const a1: {z: 1} = Object.values(a);
const a2: {z: 1} = a["x"];
declare const b: { [sym]?: true } & D1<{ [n: string]: string }>;
const b1: {z: 1} = Object.values(b);
type DeepPromised<T> =
    { [sym]?: true } &
    { [TKey in keyof T]: T[TKey] | DeepPromised<T[TKey]> | Promise<DeepPromised<T[TKey]>> };
declare const d: DeepPromised<{ [name: string]: {} | null | undefined }>;
const d2: {z: 1} = d["x"];
const d1: {z: 1} = Object.values(d);
declare function vals<T>(o: { [s: string]: T }): T[];
const d3: {z: 1} = vals(d);
async function fun<T>(p: DeepPromised<T>) {
  for (const value of Object.values(d)) {
        const awaitedValue = await value;
        const q: {z: 1} = awaitedValue;
        if (awaitedValue) { const q: {z: 1} = awaitedValue; await fun(awaitedValue); }
  }
}
