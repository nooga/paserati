// An argument for a const type parameter is typed as if written `as const`.
// expect: b
function tuple<const T extends readonly unknown[]>(v: T): T { return v; }
function any1<const T>(v: T): T { return v; }
function rest<const T extends readonly unknown[]>(...v: T): T { return v; }
function plain<T>(v: T): T { return v; }

const t: readonly ["a", 1] = tuple(["a", 1]);
// @ts-expect-error
const t2: readonly ["a", 2] = tuple(["a", 1]);
const o: { readonly k: "x"; readonly n: readonly [1, 2] } = any1({ k: "x", n: [1, 2] });
const o3 = plain({ k: "x" });
// @ts-expect-error
const o4: { k: "x" } = o3;
const r: readonly ["b", true] = rest("b", true);
// @ts-expect-error
const r2: readonly ["b", false] = rest("b", true);
r[0];
