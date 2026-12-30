import { Base } from './a';
export interface Mid extends Base { m: string }
export interface B { own: boolean }
export interface B extends Mid { more: boolean }
export interface B { late: number }
declare const b: B;
const s: string = b.x;
const t: number = b.y;
const u: string = b.late;
const k: keyof B = 'nope';
