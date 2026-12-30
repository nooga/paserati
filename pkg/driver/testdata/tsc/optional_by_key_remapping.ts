// Members sorted into required and optional by an as clause.
type Fl<T> = { [K in keyof T]: T[K] } & {};
type Ob = { o: unknown }; interface Num { o: number } interface Str { o: string } interface OptS { o: string | undefined; opt: "optional" }
type Out<S extends Record<string, Ob>> = Fl<{ -readonly [k in keyof S as S[k] extends { opt: "optional" } ? never : k]: S[k]["o"] } & { -readonly [k in keyof S as S[k] extends { opt: "optional" } ? k : never]?: S[k]["o"] }>;
type R = Out<{ id: Num; name: Str; e: OptS }>;
const a1: R = { id: 1, name: "a" };
const a2: R = { id: 1, name: "a", e: "x" };
const a3: R = { id: "1", name: "a" }; // error
const a4: R = { id: 1 }; // error
const a5: R = { id: 1, name: "a", zz: 1 }; // error
const a6: R = { id: 1, name: "a", e: 5 }; // error
declare const r: R; const n: string = r.id; // error
type R2 = Out<Pick<{ id: Num; name: Str }, "id">>;
const b1: R2 = { id: 1 }; const b2: R2 = { id: "1" }; // error
const b3: R2 = { id: 1, name: 2 }; // error
type R3 = Out<{ [k in "id" | "name"]: { id: Num; name: Str }[k] } & {}>;
const c1: R3 = { id: 1, name: "a" }; const c2: R3 = { id: 1, name: 2 }; // error
