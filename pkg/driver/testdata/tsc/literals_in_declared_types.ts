// Inference widens the literals of an object literal, not those of a type.
type V<S extends string = string> = { val: S };
declare const v: V<"a">;
declare const o: { m: V<"a"> };
declare function id<T>(t: T): T;
declare function box<T>(t: { x: T }): T;
const a: "b" = id(v).val;
const b: "b" = id(o).m.val;
const c: "a" = id(o).m.val;
const d: "b" = id({ m: v }).m.val;
const e: "b" = box({ x: o }).m.val;
const f: "k" = id({ k: "k" }).k;
let g = { k: "k", n: 1 };
g.k = "l";

declare function distinct<T extends { [K in keyof T]: Extract<T[K], V>["val"] extends Extract<T[Exclude<keyof T, K>], V>["val"] ? never : any }>(vals: T): void;
declare function v2<S extends string>(s: S): V<S>;
distinct({ m: v2("a"), n: v2("b") });
distinct({ m: v2("a") });
distinct({ m: v2("a"), n: v2("a") });
