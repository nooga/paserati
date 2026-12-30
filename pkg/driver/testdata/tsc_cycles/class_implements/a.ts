import { B, Impl } from './b';
export interface Base { x: number; go(): void }
export function use(b: B): number { return b.x; }
use(new Impl());
const s: string = new Impl().x;
