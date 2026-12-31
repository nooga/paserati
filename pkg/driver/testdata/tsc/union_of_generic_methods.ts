declare const pp: Promise<number> | PromiseLike<string>;
const a1: null = pp.then(); pp.then(v => { const z: null = v; return 1; });
const a2: null = pp.then(v => 1, e => "x");
declare const ps: Promise<number> | Promise<string>; const a3: null = ps.then(v => [v]); const a4: null = ps.catch(() => true); const a5: null = ps.finally(() => { });
interface G1 { f<T extends string>(x: T): T; } interface G2 { f<U extends string>(x: U, y?: number): U[]; } interface G3 { f<U extends number>(x: U): U[]; }
declare const g12: G1 | G2; const b1: null = g12.f("a"); g12.f(1);
declare const g13: G1 | G3; g13.f("a");
async function m() { const r: null = await pp; const s: null = await ps; }
declare const pq: Promise<number> | PromiseLike<string>; pq.then(v => { const z: null = v; return 1; });
declare function f(cb: ((x: number) => void) & ((x: string) => void)): void; f(x => { const z: null = x; });
declare function g(cb: (((x: number) => void) | undefined) & (((x: string) => void) | undefined)): void; g(x => { const z: null = x; });
declare function h(cb: (((x: number) => void) | null | undefined) & (((x: string, y: number) => void) | undefined | null)): void; h((x, y) => { const z: null = x; const w: null = y; });
