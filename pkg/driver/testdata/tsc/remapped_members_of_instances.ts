// Members with an as clause on instances made by methods.
type R<T> = { [k in keyof T as T[k] extends 1 ? never : k]: [T[k]] };
interface Obj<T> { out: R<T>; pick(): Obj<{ x: T }>; pick2(): Obj<{ [K in "id"]: T }>; p3<M>(m: M): Obj<Pick<T, keyof T & keyof M>>; p4<M>(m: M): Obj<M> }
declare const Base: Obj<{ id: number, name: string }>;
const P1 = Base.pick(), P2 = Base.pick2(), P3 = Base.p3({ id: true }), P4 = Base.p4({ id: 1 });
const a: (typeof P1)["out"] = { x: 0 }; // error
const b: (typeof P2)["out"] = { id: 0 }; // error
const c: (typeof P3)["out"] = { id: 0 }; // error
const d: (typeof P4)["out"] = { id: 0 }; // error
