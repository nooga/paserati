import { B, Mid, Gen } from "./b";
export type Wrap<T> = { [k in keyof T as T[k] extends { hidden: true } ? never : k]: T[k] };
export interface A extends Mid { a: Wrap<{ b: B; h: { hidden: true } }>; self: Wrap<{ a: A }> }
export interface Root { root: string; again: Wrap<{ x: B }> }
export interface Use<T> extends Gen<T> { u: Wrap<{ t: T; b: B }> }
declare const a: A;
export const ok1: string = a.a.b.root;
export const bad1: number = a.a.b.root;
export const ok2: number = a.self.a.a.b.size;
export const bad2: string = a.self.a.a.b.size;
a.a.h;
declare const u: Use<boolean>;
export const ok3: boolean = u.u.t && u.g.t;
export const bad3: string = u.g.t;
