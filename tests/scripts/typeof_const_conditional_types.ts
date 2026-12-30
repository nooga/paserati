// A conditional type over typeof a const is the same inside function bodies
// as after the const, for consts initialized by calls on one another too.
// expect: 1
interface Schema<T> { out: { [K in keyof T]: T[K] }; only<K extends keyof T>(k: K): Schema<Pick<T, K>>; }
type Infer<S> = S extends { out: any } ? S["out"] : unknown;
function make<T>(t: T): Schema<T> { return { out: t, only: (k: any) => make({ [k]: (t as any)[k] }) } as any; }
const User = make({ id: 1, name: "" });
const Id = User.only("id");
type User = Infer<typeof User>;
type Id = Infer<typeof Id>;
function id(u: User): Id { return { id: u.id }; }
function wrong(u: User): Id {
  // @ts-expect-error
  return { id: u.name };
}
const k: keyof User = "name";
// @ts-expect-error
const k2: keyof Id = "name";
id({ id: 1, name: "x" }).id;
