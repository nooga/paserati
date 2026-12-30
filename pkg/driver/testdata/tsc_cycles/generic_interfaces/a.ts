import { B } from './b';
export interface Holder { b: B<string> }
export interface Base<T> { x: T; self(): this }
declare const h: Holder;
const n: number = h.b.x;
const own: number = h.b.self().own;
h.b.self().nope;
