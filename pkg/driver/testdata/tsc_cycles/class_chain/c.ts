import { B } from './b';
export class C extends B { c = 3 }
export interface I extends C { i: 1 }
declare const i: I;
const x: string = i.a;
const y: string = i.next!.next!.b;
