import { A } from './a';
export class B extends A { b = 2 }
const x: string = new B().next!.c;
