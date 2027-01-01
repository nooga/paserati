type W = Partial<U>;
type X = Partial<G<string> | C | D<number>>;
type U = T1 | T2;
type G<T> = { g: T; k: 1 };
type T1 = { type: 1 };
type T2 = { type: 2 } | string;
class C { c = 1 }
class D<T> { d!: T }
declare const v: W;
const x: {q: 1} = v;
declare const w: X;
const y: {q: 1} = w;
function f(w: X) { if (typeof w === "string") return; if ("g" in w) { const q: never = w.g; } }
type Y = Partial<Tree | null>;
type Tree = { l: Tree | null; r?: Y };
declare const z: Y;
const zz: {q: 1} = z!;
const z3: {q: 1} = z!.r!.l!;
const a1: number = z!.l!.l;
const a2: X = { d: 1 }; const a3: X = {}; const a4: X = { d: "s" };
type L = Partial<Later>; type Later = string | { q: 1 }; const l1: L = "a"; const l2: L = {}; const l3: L = 5;
type M = { m?: Partial<M2 | undefined> }; type M2 = M | number; const m1: M = { m: 5 }; const m2: M = { m: { m: "x" } };
