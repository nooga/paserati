class Base { x = 1; protected p = ''; meth(): this { return this; } }
interface Mid extends Base { m: string }
interface B extends Mid { own: boolean }
declare const v: B;
const s: string = v.x;
const t: string = v.meth().own;
class C2 { x = 1; private p = ''; meth(): this { return this; } }
interface M2 extends C2 { m: string }
interface M3 extends M2 { m: string }
