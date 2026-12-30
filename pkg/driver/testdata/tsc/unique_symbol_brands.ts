// zod's brands: a member named by a unique symbol is compared like any other.
declare const brand: unique symbol;
type Brand<T extends string> = { [brand]: { [k in T]: true } };
type Id = string & Brand<"Id">;
type Other = string & Brand<"Other">;
declare const id: Id;
declare const other: Other;
const s: string = id;
const same: Id = id;
const bad1: Id = other;
const bad2: Id = "plain";
declare const plain: { [brand]: { a: 1 } };
const ok: { [brand]: { a: number } } = plain;
const bad3: { [brand]: { a: 2 } } = plain;
interface Tagged<T> { [brand]: T }
declare const tn: Tagged<number>;
const bad4: Tagged<string> = tn;
