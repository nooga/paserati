// keyof and mapped members of an instance made by pick().
type R<T> = { [k in keyof T as T[k] extends 1 ? never : k]: [T[k]] };
interface Obj<T> { out: R<T>; o4: keyof T; o5: { [k in keyof T]: [T[k]] }; pick<M>(m: M): Obj<Pick<T, Extract<keyof T, keyof M>>>; }
declare function obj<T>(t: T): Obj<T>;
const Base = obj({ id: 5, name: "" });
const P = Base.pick({ id: true });
const a: (typeof P)["out"] = { id: 0 }; // error
const b: 5 = P.out;
const c: 5 = P.o4;
const d: 5 = P.o5;
const e: 5 = P.out.id;
