import { Base } from './a';
export interface Mid extends Base { m2: string }
export interface B extends Mid { x: string }
export interface B2 extends Mid { m: number }
declare const v: B;
const s: number = v.x;
