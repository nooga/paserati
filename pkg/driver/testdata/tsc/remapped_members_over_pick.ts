// Members with an as clause over Pick and an identity mapping.
type R<T> = { [k in keyof T as T[k] extends 1 ? never : k]: [T[k]] };
type Pret<T> = { [K in keyof T]: T[K] };
interface Obj<T> { out: R<T>; o4: Pret<T>; p5<M>(m: M): Obj<Pick<T, Extract<keyof T, keyof M>>>; p6<M>(m: M): Obj<Pret<Pick<T, keyof T & keyof M>>>; p7<M>(m: M): Obj<Pret<M>> }
declare const Base: Obj<{ id: number, name: string }>;
const P5 = Base.p5({ id: true }), P6 = Base.p6({ id: 1 }), P7 = Base.p7({ id: 1 });
const c: (typeof P5)["out"] = { id: 0 }; // error
const d: (typeof P6)["out"] = { id: 0 }; // error
const e: (typeof P7)["out"] = { id: 0 }; // error
const c1: (typeof P5)["o4"] = { id: "" }; // error
const d1: (typeof P6)["o4"] = { id: "" }; // error
const e1: (typeof P7)["o4"] = { id: "" }; // error
const f: Obj<Pret<{ id: number }>>["out"] = { id: 0 }; // error
