import { Base } from './a';
export interface Mid extends Base { m: string }
export interface B extends Mid { own: boolean }
declare const b: B;
const n: number = b.x;
const bad: string = b.x;
const k: keyof B = 'x';
const k2: keyof B = 'zz';
