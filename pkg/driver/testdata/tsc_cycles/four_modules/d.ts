import { C2 } from './c';
export interface D extends C2 { d: 1 }
declare const d: D;
const s: string = d.x;
const p: Partial<D> = { x: '' };
const q: Pick<D, 'x' | 'b'> = { x: 1, b: 2 };
function f<K extends keyof D>(k: K, v: D[K]) {}
f('x', 1); f('x', ''); f('nope', 1);
