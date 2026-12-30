import { Base, P, O } from './a';
export interface Mid extends Base { m: string }
export interface B extends Mid { own: boolean }
export type Cond = B extends { x: number } ? 'yes' : 'no';
const c: Cond = 'no';
export interface Opt extends Partial<B> { z: 1 }
declare const opt: Opt;
const ox: string = opt.x;
export class Q { constructor(readonly o: B) {} get(k: "m"): B["x"] { return this.o[k]; } }
const p: P = { x: '' };
const om: O = { x: 1, m: '', own: true };
