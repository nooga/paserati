import { B } from './b';
export type Base = { x: number } & { y: string };
export type Fn<T> = { (a: T): string; [k: string]: any };
declare const v: B;
const s: string = v.x;
