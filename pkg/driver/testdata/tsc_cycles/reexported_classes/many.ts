import * as all from "./all";
import { Base } from "./all";
export class Many<T> extends all.Base<T[]> {
  size(): string { return ""; }
  first(): T { return this.value[0]; }
}
export class Partial extends Base<number> { size() { return this.value.nope; } }
export class Other extends Base<number> { constructor() { super("a", 1); } size() { return this.value; } }
