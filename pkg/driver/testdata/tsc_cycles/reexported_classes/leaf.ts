import { Base } from "./all";
export class Leaf extends Base<string> {
  size(): number { return this.value.length; }
  wrong(): number { return this.value; }
  own() { this.secret.nope; this.kind = "x"; super.leaf().nope; }
}
export default class Named extends Base {
  size() { return this.value.size().nope; }
}
Leaf.of("a");
Leaf.of(1).nope;
