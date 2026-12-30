import { B } from './b';
export interface Base { x: number }
export interface Base { y: string }
declare const b: B;
const s: string = b.x;
const t: number = b.y;
const u: string = b.late;
