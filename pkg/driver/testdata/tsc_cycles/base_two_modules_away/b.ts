import { Mid } from './mid';
export interface B extends Mid { own: boolean }
declare const b: B;
const n: number = b.x;
const bad: string = b.x;
const k: keyof B = 'x';
const k2: keyof B = 'zz';
const lit: B = { own: true, m: '', x: 1 };
