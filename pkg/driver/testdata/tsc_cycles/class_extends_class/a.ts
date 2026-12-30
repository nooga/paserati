import { Ext, G2 } from './b';
export class Base { static count = 1; x = 1; constructor(n: number) {} meth(): this { return this; } }
export class Gen<T> { val!: T; get(): T { return this.val; } }
export interface Uses extends Ext { u: string }
declare const u: Uses;
const s: string = u.x;
const t: string = u.meth().b;
const g: number = new G2<string>().val;
export const early = new Ext('no');
