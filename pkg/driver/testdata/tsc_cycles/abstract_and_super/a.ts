import { B, mk } from "./b";
import * as bb from "./b";
export abstract class A { abstract m(): void; abstract p: number; constructor(public n: number) {} b?: B; }
export class A2 extends B { constructor() { super("x"); } }
export class A3 extends bb.Abs {}
export class A4 extends bb.Abs { q() { return 1; } }
mk().n.nope;
