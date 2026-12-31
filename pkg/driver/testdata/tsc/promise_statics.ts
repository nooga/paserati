// Promise.all, race, allSettled, any, resolve, reject and try keep the types of their arguments.
const P = Promise; declare const pn: Promise<number>; declare const ps: Promise<string>; declare const arr: Promise<number>[];
const a1: null = P.all([1, ps]); const a2: null = P.all(arr); const a3: null = P.all(new Set([pn])); const a4: null = P.all([]); const a5: null = P.all([pn, ps] as const);
const b1: null = P.race([1, ps]); const b2: null = P.race(arr); const b3: null = P.race(new Set([pn]));
const c1: null = P.allSettled([1, ps]); const c2: null = P.allSettled(arr);
const d1: null = P.reject(1); const d2: null = P.reject<number>(1);
const e1: null = P.resolve(); const e2: null = P.resolve(1); const e3: null = P.resolve("a" as const); const e4: null = P.resolve(pn); const e5: null = P.resolve({ a: 1 }); const e6: null = P.resolve([1, "a"]);
const f1: null = P.try(() => 1); const f2: null = P.try((a: number) => ps, 1);
async function g<T>(x: T, xs: T[], ps: Promise<T>[]) {
  const [a, b] = await P.all([x, 1]); const n2: null = b;
  const rs = await P.all(ps); const n3: null = rs; const q = await P.all(xs.map(async x => ({ x }))); const n4: null = q;
  const r: T = await P.resolve(x);
}
async function h(): Promise<{ a: number; b?: string }> { return P.resolve({ a: 1 }); }
function i(): Promise<"a" | "b"> { return P.resolve("a"); }
function j(): Promise<[number, string]> { return P.resolve([1, "a"]); }
function k(): Promise<[number, string]> { return P.all([1, ps]); }
function l(): Promise<void> { return P.resolve(); }
function m(): Promise<string[]> { return P.resolve([]); }
function n(): Promise<string> { return P.reject(new Error("x")); }
const o: (x: number) => Promise<string> = x => P.resolve(1); const p: (x: number) => Promise<string | number> = x => x ? P.resolve(1) : P.resolve("a");
P.all([pn, ps]).then(([a, b]) => { const x: null = a; const y: null = b; });
P.all([1, 2, 3].map(x => P.resolve(x))).then(v => { const x: null = v; });
