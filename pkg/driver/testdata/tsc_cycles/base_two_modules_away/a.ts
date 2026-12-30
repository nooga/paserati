import { B } from './b';
export interface UsesB { b: B }
export interface Base { x: number; name: string }
declare const u: UsesB;
const s: string = u.b.x;
