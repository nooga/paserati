// What an async function returns when it returns a thenable without a value.
interface Th { then(f: () => void, r: (e: Error) => void): void; code(n: number): Th }
declare const t: Th;
async function a(): Promise<string> { return t; }
async function b(): Promise<string> { return t.code(1); }
async function c(): Promise<string> { return 5; }
async function d() { const x = await t; x.nope; }
const e: () => Promise<string> = async () => t;
const g: () => Promise<string> = async () => { if (Math.random() > 0.5) return t; return "a"; };
const i = async () => t; const j: Promise<1> = i(); const k: string = i();
interface R { then(f: (...a: number[]) => void): void } declare const r: R; async function n() { const x = await r; const y: string = x; }
async function o(): Promise<string> { return r; }
type A = Awaited<Th>; const p: A = 1;
