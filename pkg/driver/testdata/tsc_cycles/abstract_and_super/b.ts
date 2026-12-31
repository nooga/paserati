import { A, A2 } from "./a";
import * as aa from "./a";
export class B extends A { constructor(n: number) { super("a"); } m() {} p = 1; }
export class B2 extends A { m() {} }
export class B3 extends aa.A {}
export class B4 extends aa.A { constructor() { super("a"); } m() {} p = 2; }
export abstract class Abs { abstract q(): number; a2?: A2; }
export function mk(): B4 { return new B4(); }
