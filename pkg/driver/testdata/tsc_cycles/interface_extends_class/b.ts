import { Base } from './a';
export interface Mid extends Base { m: string }
export interface B extends Mid { own: boolean }
declare const v: B;
const s: string = v.x;
const t: string = v.meth().own;
const k: keyof B = 'q';
export class Ext extends Base { b?: B }
const e: string = new Ext().x;
