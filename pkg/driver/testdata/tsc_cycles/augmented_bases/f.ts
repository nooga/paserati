import { v, type GP } from "./e";
declare module "./a" { interface Plain { extra: string } }
declare module "./e" { interface GG<T> { more(t: T): GG<T> } interface Sub { own: string } }
const a: 1 = v.gp.extra; const b: 1 = v.sub.more("a"); v.s2.more("x"); const c: 1 = v.s2.more(2).more(2).gg; v.sub.own.nope;
declare const g: GP<3>; const d: 1 = g.extra; const e: 1 = g.nope;
