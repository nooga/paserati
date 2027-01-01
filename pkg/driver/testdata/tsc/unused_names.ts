// @unused
import type { X1 } from "./nope1";
import D2, { a2, b2 as c2 } from "./nope2";
import D3, * as ns3 from "./nope3";
import { _u } from "./nope4";
import eq = require("./nope5");
import * as used from "./nope6";
/** see {@link Linked} and {@linkcode used.y} */
import { Linked, NotLinked } from "./nope7";

const [h1, , h2] = [1, 2, 3], { q1, ...rest1 } = { q1: 1, q2: 2 };
const { z1, z2 } = { z1: 1, z2: 2 }, z3 = 1;
var v1 = 1, v2 = 2;
let w1 = 1, w2 = 2; w2 = 3; console.log(w1);
let inc = 0; inc++;
let plus = 0; plus += 1;
let coal: number | undefined; coal ??= 1;
const { only } = { only: 1 };
const { deep: { er } } = { deep: { er: 1 } };
const { ren: _ren, ren2: nren, _plain } = { ren: 1, ren2: 2, _plain: 3 };
const { dflt = 5, nested: [n0, _n1] } = { dflt: 1, nested: [1, 2] };
enum E1 { A, B = A }
enum E2 { A } namespace E2 { export const c = 1; }
namespace N1 { const inner = 1; export const outer = 2; export function f() { return outer; } let wr = 1; wr = 2; }
namespace N2 { export type T = number; } type UsesN2 = N2.T; export type Ex = UsesN2;
interface Self { next: Self } type Rec = { r: Rec }; class Cl { m(): Cl { return new Cl(); } } function fn(): void { fn(); }
class St { static s: St; static make() { return St.s; } }
function both(a: number, _b: number, { c, d }: any, [e, _f]: any, { g }: any, [i, j]: any, { k, ...l }: any, ...r: any[]) { let x = a; { let x = 1; } }
export function tp<T, U extends T, _V>(x: U) { return x; }
export function tp2<T, U>() {} export function tp3<T>() {} export class K<A, B> { a!: A; } export interface I<A> {} export type Al<A, B> = B;
export type Fn = <T>(x: number) => void; export type Ctor = new <T, U>(x: T) => void; export type O = { m<T>(): void; <U>(): void; new <W>(): void; m2<T>(x: T): T };
export interface Ov { m<T>(x: T): void; m<T>(): void; n<T>(): void; n<T>(x: T): void; }
export type Cond<T> = T extends [infer A, infer B] ? A : T extends (infer C)[] ? 1 : T extends { a: infer _D } ? 2 : 3;
export type Cond2<T> = T extends (a: infer A, b: infer A) => infer R ? R : never; export type Mp<T> = { [K in keyof T]: 1 };
export function ov<T>(x: T): void; export function ov<T>(x: any): void {}
export function dflts(a = 1, b = a) { for (const o of []) { } for (const _o of []) { } for (const i in {}) { } for (let i = 0, n = 2; i < 1;) { } for (let j = 0, k = 1; ;) { } }
try { } catch (e) { } try { } catch ({ message }) { }
switch (1 as number) { case 1: let sw = 1; break; case 2: let sw2 = 1; sw2; }
export const fe = function named(a: number) { }; export const ce = class Nm<T> { };
export class Pv { private a = 1; private b = 2; private c = 1; #d = 1; #e = 1; #f = 1; private static s = 1; private static t = 1; private get g() { return 1; } private get h() { return 1; } private set h(v) { } private set only(v: number) { } private set unusedSet(v: number) { } private m() { this.m(); } private n() { [1].map(() => this.n()); } private o(): void; private o(x?: number) { }
  constructor(private p1: number, private readonly p2: number, public p3: number, readonly p4: number, p5: number, private _p6: number) { this.b = 3; this.c++; this.#e = 2; this.only = 1; if (#f in this) { } Pv.s = 1; }
  use() { return [this.a, Pv.t, this.p2, this.g]; } static { let inStatic = 1; } private "quoted" = 1; private ["comp"] = 1; private 12 = 1; }
export class Ds { private a = 1; private b = 1; private c = 1; private d = 1; private e = 1; m() { const { a, b: bb } = this; console.log(a, bb); let c; ({ c } = this); console.log(c); return this["d"]; } n(k: "e") { return this[k]; } }
declare const amb: number; declare function ambf<T>(): void; declare class AmbC<T> { private x: number; } declare namespace AmbN { const y: number; }
export declare function exAmb<T>(x: number): void;
type Param<T> = { f(a: T): void }; export type UP = Param<string>; const typeofOnly = 1; export type TO = typeof typeofOnly;
function guard(x: unknown): x is string { return true; } export const g1 = guard;
const obj = { a: 1, m(z: number) { }, get q() { const un = 1; return 1; } }; export { obj as default };
label: for (; ;) { break label; }
function shadow(shadow: number) { } const destr = 1; let t1 = 1; [t1] = [2]; let t2 = 1; ({ t2 } = { t2: 1 }); let t3 = 1; ({ x: t3 } = { x: 1 }); let t4: number[] = []; [...t4] = [1]; let t5 = 1; for (t5 of [1]) { }
using _res = null; using res = null;
export function inner() { var hoisted = 1; if (1) { var inBlock = 1; var inBlock2 = 2; inBlock2; } function deadFn() { } class DeadC { } interface DeadI { } type DeadT = 1; enum DeadE { } }
export function thisP(this: Date, x: number) { } export class Acc { set v(x: number) { } } export abstract class Abs { abstract m(x: number): void; private constructor(x: number) { } }
