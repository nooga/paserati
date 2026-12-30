import { B } from './b';
export interface Base { x: number; m: string }
declare const v: B;
const s: string = v.x;
