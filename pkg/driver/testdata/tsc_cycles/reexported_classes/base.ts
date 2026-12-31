import * as all from "./all";
import { Leaf } from "./all";
export abstract class Base<T = Leaf> {
  protected secret = 1;
  readonly kind: string = "base";
  constructor(public value: T, count: number) {}
  abstract size(): number;
  leaf(): Leaf { return new all.Leaf("a", 1); }
  many(): all.Many<T> { return new all.Many<T>([this.value], 1); }
  static of(n: number): string { return String(n); }
}
new Base("a", 1);
new all.Leaf("a", 1).nope;
new Leaf(1, 1);
