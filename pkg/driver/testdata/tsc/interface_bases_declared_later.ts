export type O = Omit<B, 'own'>;
const o: O = { m: '' };
const om: O = { x: 1, m: '', own: true };
export type Cond = B extends { x: number } ? 'yes' : 'no';
const c: Cond = 'no';
export interface Opt extends Partial<B> { z: 1 }
export type P = Pick<B, 'x'>;
const p: P = { x: '' };
export type K = keyof B;
const k: K = 'zz';
type X = B['x'];
const x: X = '';
type V = B[keyof B];
const v: V = {};
type F = (k: keyof B) => void;
declare const f: F;
f('x'); f('q');
export interface B extends Mid { own: boolean }
export interface Mid extends Base { m: string }
export interface Base { x: number; o?: string }
declare const opt: Opt;
const ox: string = opt.x;
