import { ParentThing, Plain } from './parent';
declare module './parent' {
    interface ParentThing { add: (a: number, b: number) => number; }
    interface Plain { extra: string }
}
export function child1(prototype: ParentThing) {
    prototype.add = (a: number, b: number) => a + b;
    const s: string = prototype.add(1, 2);
    const z: string = prototype.z;
}
export interface Sub extends Plain { s: 1 }
declare const sub: Sub;
const e: number = sub.extra; const p: string = sub.p;
