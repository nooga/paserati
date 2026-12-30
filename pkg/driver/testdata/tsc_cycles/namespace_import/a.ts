import * as b from './b';
export interface Base { x: number }
declare const v: b.B;
const s: string = v.x;
const k: keyof b.B = 'q';
