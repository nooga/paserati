import { Base } from './a';
export interface Mid extends Base { m: string }
export interface B extends Mid { own: boolean }
export class Impl implements B { x = 1; m = ''; own = true; go() {} }
export class Bad implements B { m = ''; own = true; go() {} }
export class Bad2 implements B { x = ''; m = ''; own = true; go() {} }
export abstract class Abs implements B { abstract x: number; m = ''; own = true; go() {} }
class Sub extends Abs { x = ''; }
const b: B = new Bad();
