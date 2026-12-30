// Members named by a unique symbol are compared, and a conditional over
// S[k] waits for the mapped type's key.
// expect: 3

declare const brand: unique symbol;
type Brand<T extends string> = { [brand]: { [k in T]: true } };
type Id = string & Brand<"Id">;
type Other = string & Brand<"Other">;
const id = "abc" as Id;
const same: Id = id;
// @ts-expect-error
const other: Other = id;
// @ts-expect-error
const plain: Id = "abc";

type NoUndefined<T> = T extends undefined ? never : T;
type Out<T> = T extends { out: any } ? T["out"] : unknown;
interface Req<T> { v: NoUndefined<Out<T>> }
type S = { a: { out: string | undefined } };
type M = { [k in keyof S]: Req<S[k]> };
const m: M = { a: { v: same } };
const v: string = m.a.v;
// @ts-expect-error
const none: M = { a: { v: undefined } };

v.length;
