interface P { name: string; age?: number }
declare const p: P; declare const ps: P[]; declare const cls: new (a: number) => Date; declare function fn(a: number, b: string): boolean;
const a1: never = Reflect.get(p, "name"); const a2: never = Reflect.ownKeys(p); const a3: never = Reflect.getPrototypeOf(p);
const a4: never = Reflect.apply(fn, null, [1, "a"]); const a5: never = Reflect.construct(cls, [1]); const a6: never = Reflect.getOwnPropertyDescriptor(p, "name");
Reflect.set(p, "name", 1); Reflect.apply(fn, null, [1]); Reflect.get(1, "a"); const a7: never = Reflect.has(p, "x");
const px = new Proxy(p, { get(t, k, r) { const v: never = Reflect.get(t, k, r); return Reflect.get(t, k, r); }, set(t, k, v, r) { return Reflect.set(t, k, v, r); }, has(t, k) { return Reflect.has(t, k); }, ownKeys(t) { return Reflect.ownKeys(t); } });
const b1: never = structuredClone(p); const b2: never = structuredClone(ps); const b3: never = structuredClone({ a: [1] });
async function f() {
  const c1: never = await Array.fromAsync([1, 2]); const c2: never = await Array.fromAsync([Promise.resolve(1)]); const c3: never = await Array.fromAsync(g(), v => String(v)); const c4: never = await Array.fromAsync(g());
  const c5: never = await Array.fromAsync(new Set([1])); }
async function* g() { yield 1; }
const d1: never = ps.flatMap(x => x.name.split("")); const d2: never = ps.flatMap(x => x.age ?? []); const d3: never = ps.concat({ name: "a" }); ps.concat({ nme: "a" }); ps.concat([{ name: 1 }]);
const d4: never = [1].concat([2], 3, [4, 5]); const d5: never = (["a"] as string[]).concat(["b"] as const); const d6: never = ([] as P[]).concat(ps, ps); const d7: never = [[1], [2]].concat([[3]]);
const d8: never = ([1, [2, [3, [4]]]] as const).flat(); const d9: never = [[[1]], [["a"]]].flat(Infinity); const d10: never = [1, [2, "a"]].flat(); const d11: never = ps.map(x => [x.name]).flat();
const e1: never = ([1, 2] as readonly number[]).concat([3]); const e2: never = ([[1]] as readonly number[][]).flat(); const e3: never = ([1, "a"] as [number, string]).concat([1]); const e4: never = ([1, "a"] as [number, string]).flatMap(v => [v]);
const e5: never = (<string[] | number[]>[]).concat([]); const e6: never = ([] as string[]).concat(...[["a"]]); const e7: never = [].concat([1] as any); const e8 = [].concat([1]);
Object.keys(null); Object.keys(undefined); Object.values(null); Object.entries(1); Object.assign(null, {}); Object.create(1); Object.hasOwn(1, "a");
Object.defineProperty(p, "x", { get() { return this.y; }, enumerable: true }); Object.defineProperty(p, "x", { value: 1, writble: true }); Object.defineProperties(p, { a: { value: 1 }, b: { get: () => 1 } });
const d: PropertyDescriptor = { set(v) { v.x; } }; const dd = Object.getOwnPropertyDescriptor(p, "a"); dd.value; dd!.value.x; const ddd: never = dd;
const s1: never = Object.entries(p).map(([k, v]) => [k, v]); const s2: never = Object.keys(p).map(k => p[k]); const s3: never = Object.fromEntries(ps.map(x => [x.name, x])); const s4: never = Object.fromEntries(ps.map(x => [x.name, x] as const));
const s5: never = Object.entries({ a: p, b: p }).sort(([, a], [, b]) => a.name < b.name ? 1 : -1)[0]; const s6: never = Object.values<number>({ a: 1 }); Object.values<number>({ a: "x" });
for (const [k, v] of Object.entries({ a: 1, b: 2 })) { const z: never = v; const w: never = k; }
const s7: never = new Map(Object.entries({ a: 1 })); const s8: never = new Set(Object.keys(p)); const s9: never = [...new Map(Object.entries({ a: p })).values()].map(x => x.name); const s10: never = Object.groupBy(ps, x => x.name);
