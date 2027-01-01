// A type of a block or namespace is in scope for all of it: one declared
// below its use hides an outer or built-in type of the name.
export {};
class Zone { outer = 1; }
namespace Shop {
  export type Any = Zone | Navigator;
  export class Zone { inner = 1; }
  export interface Navigator { inner: number }
  export class Port { link?: Zone; next?: Performance; }
  export class Performance { score = 2; }
}
declare const any: Shop.Any;
any.inner.toFixed();
any.outer;
new Shop.Port().link?.inner.toFixed();
new Shop.Port().next?.score.toUpperCase();
function local(z: Zone) {
  type Pair = [Zone, Storage, Level, Kind];
  class Zone { k = 1; }
  interface Storage { size: number }
  enum Level { Low, High }
  type Kind = "a" | "b";
  const pair: Pair = [new Zone(), { size: 1 }, Level.Low, "a"];
  pair[0].k.toFixed();
  pair[1].size.toFixed();
  pair[0].outer;
  const wrong: Pair = [new Zone(), { size: "1" }, Level.High, "c"];
  return z.outer;
}
if (local(new Zone()) > 0) {
  type List = Node2[];
  class Node2 { next: Node2 | null = null; value = 1; }
  const list: List = [new Node2()];
  list[0].next?.next?.value.toFixed();
  list[0].next.value;
}
