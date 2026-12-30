// expect: 3
// A namespace's types and classes may be named before the checker reaches
// their declarations: from another namespace, a merged body or a type.
namespace A {
  export interface Uses { later: B.Later; deep: B.Inner.Deep; alias: B.Alias }
  export class First { make(): B.Second | null { return null; } n = 1; }
}
namespace B {
  export type Alias = Later["v"];
  export interface Later { v: number; back?: A.Uses }
  export namespace Inner { export interface Deep { list: Later[] } }
  export class Second extends A.First { m = 2; }
}
namespace B {
  export const again: Later = { v: 1 };
}
namespace P { export class Base<T> { q(): Q.Sub<T> | null { return null; } t!: T; } }
namespace Q { export class Sub<T> extends P.Base<T> { s = 1; } }
const viaBase: P.Base<string> = new Q.Sub<string>();
const text: string = new Q.Sub<string>().t;
interface Level { k: Level.Name }
namespace Level { export type Name = "a" | "b"; export const names = { first: "a" as Name }; }
import names = Level.names;
const first: Level.Name = names.first;
const uses: A.Uses = { later: { v: 1 }, deep: { list: [] }, alias: 3 };
const second = new B.Second();
second.n + second.m;
