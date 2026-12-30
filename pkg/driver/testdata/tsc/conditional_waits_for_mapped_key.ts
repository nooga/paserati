// NoUndefined<output<S[k]>> is decided once k is known, and distributes.
type Output<T> = T extends { z: { output: any } } ? T["z"]["output"] : unknown;
type NoUndefined<T> = T extends undefined ? never : T;
interface Opt { z: { output: string | undefined } }
interface Required1<T> { v: NoUndefined<Output<T>>; inner: T }
type S = { id: Opt; n: { z: { output: number } } };
type M = { [k in keyof S]: k extends "id" ? Required1<S[k]> : S[k] };
declare const m: M;
const ok1: string = m.id.v;
const bad1: number = m.id.v;
const ok2: Opt = m.id.inner;
const bad2: Required1<Opt> = m.n;
const same: Required1<Opt> = m.id;
type N = { [k in keyof S]: NoUndefined<Output<S[k]>> };
declare const n: N;
const ok3: string = n.id;
const bad3: boolean = n.id;
