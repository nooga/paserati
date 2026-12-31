// Promise.all of an array literal or a const tuple is a promise of a tuple.
interface A { id: string } interface B { id: string; fieldB: string }
async function f() {
  const pa = async (): Promise<A[]> => { return [] }; const pb = async (): Promise<B[]> => { return [] };
  const [a, b] = await Promise.all([pa(), pb()]);
  const n1: null = a; const n2: null = b;
}
async function g(pa: () => Promise<A[]>, pb: () => Promise<B[]>) {
  const [a, b] = await Promise.all([pa(), pb()]); const n1: null = a; const n2: null = b;
}
type MaybePromise<T> = T | Promise<T> | PromiseLike<T>; declare function mp<T>(value: T): MaybePromise<T>;
async function h() { let x: number; let y: string; [x, y] = await Promise.all([mp(1), mp("2"), mp(true)]); const r: null = await Promise.all([mp(1), mp("2")]);
  const ps = [Promise.resolve(0)] as const; Promise.all(ps).then((r) => { const a: null = r[0]; const b = r[1]; }); }
const psc = [Promise.resolve(0)] as const;
const q = Promise.all(psc);
q.then(r => { const a: null = r; });
declare function two<T extends readonly unknown[] | []>(x: T): T; let x: number; let y: string; [x, y] = two([1, "a"]);
interface L { a: boolean }
declare function all<T extends readonly unknown[] | []>(v: T): Promise<{ -readonly [P in keyof T]: Awaited<T[P]> }>;
declare function al0<T extends readonly unknown[] | []>(v: T): Promise<T>;
declare function al3<T>(v: T[]): Promise<Awaited<T>[]>;
async function f(from: L[]) { const e1: [L, number][] = await al0(from.map((e) => [e, 1])); }
async function g(from: L[]) { const e1: [L, number][] = await al3(from.map((e) => [e, 1])); }
async function h(from: L[]) { const e1: [L, number][] = await al3(from.map(async (e) => [e, 1])); }
async function i(from: L[]) { const e1: [L, number][] = await all(from.map((e) => [e, 1])); }
async function j(from: L[]) { const e1: Promise<[L, number][]> = all(from.map((e) => [e, 1])); }
