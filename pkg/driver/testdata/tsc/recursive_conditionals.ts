// Aliases that refer to themselves in a branch, over types not known yet: the
// branches wait for the condition. (After expect-type, which vitest uses.)
type Segment<T, K> = T extends { type: string } ? K extends "items" ? "[n]" : `(${K & string})` : `.${K & string}`;
type Leaves<T, P extends string> = T extends string ? {}
  : T extends { type: "any" } ? { [K in P]: T["type"] } & { leaf: true }
  : T extends any[] ? Leaves<{ [i in keyof T]: T[i] }, P>
  : { [K in keyof T]: Extract<Leaves<T[K], `${P}${Segment<T, K>}`>, { leaf: true }> }[keyof T];
declare const a: Leaves<{ x: { type: "any" }, y: { z: { type: "any" } } }, "">;
const a1: { q: 1 } = a;

type Not<T extends boolean> = T extends true ? false : true;
type IsNever<T> = [T] extends [never] ? true : false;
type UnionToIntersection<U> = (U extends any ? (u: U) => void : never) extends (i: infer I) => void ? I : never;
type LastOf<U> = UnionToIntersection<U extends any ? () => U : never> extends () => infer R ? R : never;
type Tuplify<U, L = LastOf<U>> = IsNever<U> extends true ? [] : [...Tuplify<Exclude<U, L>>, L];
type Keys<T> = Tuplify<keyof T>;
type Same<A, B> = IsNever<Exclude<Keys<A>[number], Keys<B>[number]>>;
declare function same<A, B>(a: A, b: B, ...bad: Same<A, B> extends true ? [] : [never]): void;
same({ x: 1, y: 2 }, { x: 1, y: 2 });
same({ x: 1, y: 2 }, { x: 1 });
const none: Tuplify<never> = [1];
const no: Not<IsNever<"a">> = false;
