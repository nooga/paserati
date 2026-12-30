import * as a from './a';
export interface Mid extends a.Base { m: string }
export interface B extends Mid { own: boolean }
declare const v: B;
const s: string = v.x;
const k: keyof B = 'q';
