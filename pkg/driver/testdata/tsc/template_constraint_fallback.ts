// A candidate that breaks its constraint is replaced by it, also when it was
// inferred from a template.
declare function pn<T extends number>(x: `${T}px`): T;
pn("axpx");
declare function pm<T extends number>(x: { a: T }): T;
pm({ a: "x" });
declare function po<T extends "a" | "b">(x: `${T}px`): T;
po("cpx"); po("apx");
