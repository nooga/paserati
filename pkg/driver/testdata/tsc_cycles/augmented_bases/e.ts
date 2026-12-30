import { type Plain } from "./a";
export interface GP<T> extends Plain { t: T }
export interface GG<T> { gg: T; self: GG<T> }
export interface Sub extends GG<string> { s: 1 }
export interface Sub2<T> extends GG<T> { s2: 1 }
export declare const v: { gp: GP<1>; sub: Sub; s2: Sub2<2> };
export const early: 1 = v.gp.p; export const early2: 1 = v.s2.gg;
