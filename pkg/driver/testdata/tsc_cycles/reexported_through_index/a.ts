import { B } from './index';
export interface Base<T = string> { x: T }
declare const v: B;
const s: number = v.x;
