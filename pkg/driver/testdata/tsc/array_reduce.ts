// reduce and reduceRight have a type for each way of calling them.
export {};
const ns = [1, 2], ss: readonly string[] = ["a"];
const sum: number = ns.reduce((a, b) => a + b, 0);
const max: number = ns.reduce((a, b) => a > b ? a : b);
ns.reduce((a, b) => a + b, 0).nope;
ns.reduce((a, b) => a + b).nope;

const counts = ss.reduce<Record<string, number>>((m, k) => { m[k] = 1; return m; }, {});
counts.a.toFixed();
ss.reduce<Record<string, number>>((m, k) => { m[k] = k; return m; }, {}).x.nope;
const byKey = ss.map(String).filter(Boolean).reduce<Record<string, number>>((m, k) => { m[k] = 1; return m; }, {});
byKey.a.nope;

const list = ss.reduce((m, k) => m.concat(k), [] as string[]);
list.nope;
const len: number = ss.reduceRight((m, k, i, all) => m + k.length + i + all.length, 0);
ss.reduceRight((m, k) => m + k.length, 0).nope;
const seen = ss.reduce((m, k) => m.set(k, k.length), new Map<string, number>());
seen.get("a")!.nope;
const wrong: string = ns.reduce((a, b) => a + b, 0);
