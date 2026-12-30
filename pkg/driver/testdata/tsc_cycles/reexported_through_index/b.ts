import { Base } from './index';
export interface Mid extends Base { m: string }
export interface B extends Mid { own: boolean }
declare const v: B;
const s: number = v.x;
const k: keyof B = 'q';
type V<T> = T extends Base<infer U> ? U : never;
const vv: V<B> = 1;
