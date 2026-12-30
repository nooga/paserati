import { B, C } from './b';
export interface Base { x: number }
export interface A2 extends B { a2: C }
export class K implements A2 { a2 = null as any as C; own = true; m = ''; x = 1 }
declare const a: A2;
const s: string = a.x;
const s2: string = a.a2.x;
const z: A2 = { own: true, m: '', a2: null as any as C };
