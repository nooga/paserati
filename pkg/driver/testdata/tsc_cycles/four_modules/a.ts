import { D } from './d';
export type Keys = keyof D;
export interface Base { x: number }
const k: Keys = 'x';
const k2: Keys = 'q';
declare const d: D;
const s: string = d.x;
