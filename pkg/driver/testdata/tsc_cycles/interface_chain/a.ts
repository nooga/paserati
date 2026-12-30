import { B } from './b';
export interface Base { x: number; name: string }
export interface UsesB { b: B }
declare const u: UsesB;
const s: string = u.b.x;
u.b.nope;
