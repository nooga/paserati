import { B } from './b';
export interface Base { x: number; o?: string }
export type P = Partial<B>;
export type O = Omit<B, 'own'>;
export type R = { [K in keyof B]: B[K] };
const p: P = { x: '' };
const o: O = { m: '' };
const r: R = { m: '', own: true };
