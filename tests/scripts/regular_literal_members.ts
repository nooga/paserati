// expect: a
// A declared or asserted literal type does not widen inside an object or
// array literal; one written there, or inferred from one, does.
declare function declared(): "a";
function id<T>(x: T): T { return x; }
class Has { readonly inferred = "a"; typed: "a" = "a"; }
const key: "a" = "a";
const boxed = { asserted: "a" as const, key, typed: new Has().typed, deep: { key } };
const keep: { asserted: "a"; key: "a"; typed: "a"; deep: { key: "a" } } = boxed;
const list = ["a" as const, key];
const keepList: "a"[] = list;
let open = { fresh: "a", inferred: id("a"), field: new Has().inferred };
open = { fresh: "b", inferred: "c", field: "d" };
let word = id("a");
word = "other";
keep.asserted;
