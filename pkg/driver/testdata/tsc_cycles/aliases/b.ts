import { Base, Fn } from './a';
export interface Mid extends Base { m: string }
export interface B extends Mid { own: boolean }
export interface F1 extends Fn<number> { q: 1 }
export interface F2 extends F1 { r: 1 }
declare const v: B, f: F2;
const s: string = v.x; const t: number = v.y;
const c: number = f(1); f('');
