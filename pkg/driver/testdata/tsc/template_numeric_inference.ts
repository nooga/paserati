// `infer X extends number` in a template literal type reads the number, boolean,
// bigint or literal that the text spells.
type SN<T extends string> = T extends `${infer N extends number}` ? N : never;
const b1: SN<"100"> = 5;
type U = SN<`${1|2}${0|1}`>; const b2: U = 5;
type Q<K> = [K] extends [never] ? number : K;
interface I { a?: unknown; b?: string }
type T1<R extends I> = Q<keyof R["a"]>; const b3: T1<I> = "x";
type T2<R extends I> = [keyof R["a"]] extends [never] ? number : 0; const b4: T2<I> = "x";
type T3<R extends I> = Q<R["a"]>; const b5: T3<{ a: never }> = "x";
type T4<R> = Q<keyof R>; const b6: T4<{}> = "x";
type FD<C extends number> = `${C}` extends `${infer F extends 1|2}${number}` ? `${F}xx` : never; const b7: FD<200> = 5;
type SB<T extends string> = T extends `${infer N extends boolean}` ? N : never; const b8: SB<"true"> = 5;
type SG<T extends string> = T extends `${infer N extends bigint}` ? N : never; const b9: SG<"12"> = 5;
type SL<T extends string> = T extends `${infer N extends 1 | "b"}x` ? N : never; const b10: SL<"1x"> = 5; const b11: SL<"bx"> = 5; const b12: SL<"cx"> = 5;
