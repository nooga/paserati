// A generic method returning its interface over a mapped type.
type Prettify<T> = { [K in keyof T]: T[K] } & {};
interface S<O> { _zod: { output: O; optout?: "optional" | undefined } }
interface OptS { _zod: { optout: "optional" } }
type Out<T> = Prettify<
  { -readonly [k in keyof T as T[k] extends OptS ? never : k]: T[k] extends S<any> ? T[k]["_zod"]["output"] : 0 } &
  { -readonly [k in keyof T as T[k] extends OptS ? k : never]?: T[k] extends S<any> ? T[k]["_zod"]["output"] : 0 }>;
interface Obj<T> {
  out: Out<T>;
  shape: T;
  pick<M extends { [K in keyof T]?: true }>(m: M): Obj<Prettify<Pick<T, Extract<keyof T, keyof M>>>>;
  ext<U>(u: U): Obj<Prettify<Omit<T, keyof U> & U>>;
}
declare function obj<T>(t: T): Obj<T>;
declare const num: S<number>, str: S<string>;
const Base = obj({ id: num, name: str });
const P = Base.pick({ id: true });
const a: Obj<{ id: S<number> }>["out"] = { id: "s" }; // error
const b: (typeof P)["out"] = { id: "s" }; // error
const c: Out<Prettify<Pick<{ id: S<number>, name: S<string> }, "id">>> = { id: "s" }; // error
const d: number = P.out; // error
const e: number = P.shape; // error
const E1 = Base.ext({ age: num });
const f: (typeof E1)["out"] = { id: 1, name: "", age: "s" }; // error
