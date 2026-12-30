import { Base, A2 } from './a';
export interface Mid extends Base { m: string }
export interface B extends Mid { own: boolean }
export interface C extends A2 { c: 1 }
declare const c: C;
const s: string = c.x;
const t: string = c.a2.a2.x;
const k: keyof C = 'zz';
const k3: (keyof C)[] = ['x', 'm', 'own', 'a2', 'c'];
