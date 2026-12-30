import { B } from './b';
export class Base { x = 1; protected p = ''; meth(): this { return this; } }
declare const v: B;
const s: string = v.x;
const t: string = v.meth().own;
