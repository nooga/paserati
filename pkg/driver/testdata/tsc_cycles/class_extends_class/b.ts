import { Base, Gen, Uses } from './a';
export class Ext extends Base { b?: boolean }
export class Own extends Base { constructor() { super("x"); } own(): string { return this.x; } }
export class G2<U> extends Gen<U> { more?: Uses }
const e: string = new Ext(1).x;
const f = new Ext('1');
const c: string = Ext.count;
const o: number = new Own().own();
const g: number = new G2<string>().get();
const k: keyof Ext = 'zz';
class Bad extends Base { x = 'str'; }
const n: number = new G2<number>().more!.u;
