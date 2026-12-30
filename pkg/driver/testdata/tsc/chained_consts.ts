// Types derived from consts initialized by calls on one another.
type Prettify<T> = { [K in keyof T]: T[K] } & {};
interface S<O> { _zod: { output: O; optout?: "optional" | undefined } }
interface OptS { _zod: { optout: "optional" } }
type Shape = { [k: string]: S<any> };
type Out<T extends Shape> = Prettify<
  { -readonly [k in keyof T as T[k] extends OptS ? never : k]: T[k]["_zod"]["output"] } &
  { -readonly [k in keyof T as T[k] extends OptS ? k : never]?: T[k]["_zod"]["output"] }>;
interface Obj<T extends Shape> {
  _zod: { output: Out<T> };
  shape: T;
  pick<M extends { [K in keyof T]?: true }>(m: M): Obj<Prettify<Pick<T, Extract<keyof T, keyof M>>>>;
  ext<U extends Shape>(u: U): Obj<Prettify<Omit<T, keyof U> & U>>;
}
declare function obj<T extends Shape>(t: T): Obj<T>;
declare const num: S<number>, str: S<string>;
type Infer<T> = T extends { _zod: { output: any } } ? T["_zod"]["output"] : unknown;
const Base = obj({ id: num, name: str });
const x0: number = null! as Infer<typeof Base>; // error
const b0: Infer<typeof Base> = { id: "s", name: "" }; // error
const P = Base.pick({ id: true });
const b1: Infer<typeof P> = { id: "s" }; // error
const E1 = Base.ext({ age: num });
const b2: Infer<typeof E1> = { id: 1, name: "", age: "s" }; // error
type PP = Infer<typeof P>;
const b3: PP = { id: "s" }; // error
const b4: PP["id"] = "s"; // error
