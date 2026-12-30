// expect: 1,7,3

// An enum is a type anywhere in its scope, and `declare enum` declares one
// without any code.
type First = Level.Low;
interface Item {
  level: Level;
  kind: Level.High;
}
type Names = { [k in Level]?: string };
declare enum Host {
  A,
  B,
}
type HostNames = { [k in Host]?: string };
enum Level {
  Low = 1,
  High,
}
declare const enum Inline {
  Seven = 7,
}

namespace N {
  export type T = Inner.X;
  export interface I {
    v: Inner;
  }
  export enum Inner {
    X = 3,
  }
}

const low: First = Level.Low;
const item: Item = { level: Level.Low, kind: Level.High };
const names: Names = { [Level.Low]: "low" };
const hosts: HostNames = {};
const inner: N.T = N.Inner.X;
item.level + "," + Inline.Seven + "," + inner;
