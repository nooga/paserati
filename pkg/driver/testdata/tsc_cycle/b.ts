import { Root, Wrap, A, Use } from "./a";
export interface Mid extends Root { mid: Wrap<{ b: B }> }
export interface B extends Mid { size: number; back: Wrap<{ a: A }> }
export interface Gen<T> { g: Wrap<{ t: T; use: Use<T> }> }
declare const b: B;
export const ok1: number = b.back.a.a.b.again.x.size;
export const bad1: string = b.back.a.a.b.again.x.size;
export const ok2: string = b.mid.b.root;
export const bad2: boolean = b.mid.b.root;
declare const g: Gen<number>;
export const ok3: number = g.g.use.u.t;
export const bad3: string = g.g.use.u.t;
