import { Base } from './a';
export interface Mid extends Base { m: string }
export interface B extends Mid { own: boolean }
export type PB = Partial<B>;
export type G<T> = Pick<B, 'x' | 'm'> & { g: T };
export interface Opt extends PB { z: 1 }
export interface Gen extends G<string> { z: 1 }
export interface Req extends Required<PB> { z: 1 }
declare const opt: Opt; declare const gen: Gen; declare const req: Req;
const ox: string = opt.x;
const om: number = opt.m;
const gx: string = gen.x;
const gg: number = gen.g;
const go = gen.own;
const rx: string = req.x;
const ro: undefined = req.own;
