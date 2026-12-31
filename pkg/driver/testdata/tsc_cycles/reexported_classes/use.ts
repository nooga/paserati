import * as all from "./all";
import { Leaf, Many, Named, Renamed, type Base } from "./all";
const leaf = new Leaf("a", 1);
leaf.value.nope;
leaf.secret;
leaf.many().first().nope;
leaf.many().value.nope;
new Many<number>([1], 1).first().nope;
new Named(leaf, 1).value.value.nope;
new Named("a", 1);
new Renamed().value.nope;
const b1: Base<number> = leaf;
const b2: Base<string> = leaf;
const b3: all.Base = new all.Named(leaf, 1);
const b4: all.Base = leaf;
class Mine extends all.Leaf { size() { return "a"; } }
class Fine extends all.Many<Leaf> { deep() { return this.first().value.nope; } }
