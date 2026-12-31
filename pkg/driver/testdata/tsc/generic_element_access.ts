// T[K] inside the function: read through its constraint, written through none.
class C { static [s: string]: number; static [s: number]: 42 }
C[2] = 2; const a: null = C[2]; declare const o: { [s: string]: number; [n: number]: 42 }; o[2] = 2; const b: null = o[2];
function f17(obj: readonly [string | number]) { const isString = typeof obj[0] === "string"; if (isString) { let s: string = obj[0]; } }
function f18(obj: [string | number]) { if (typeof obj[0] === "string") { let s: string = obj[0]; } }
interface I { a: number; b?: string; c: { x: number } | null }
function h<K extends keyof I>(i: I, k: K) { const v = i[k]; if (v !== null && v !== undefined) v.toString(); if (v != null) v.toString(); if (v !== null) { const q: null = v; } }
