import { Base } from './a';
export interface Mid<T> extends Base<T[]> { m: T }
export interface B<T> extends Mid<T> { own: T }
declare const b: B<string>;
const n: number = b.x;
const ok: string[] = b.x;
const k: keyof B<number> = 'x';
const k2: keyof B<number> = 'zz';
export type Early = B<boolean>;
declare const e: Early;
const eb: boolean = e.x;
function g<T>(b: B<T>): T { return b.x; }
const inf: number = g(b);
