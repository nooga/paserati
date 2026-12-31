// A generic call's type arguments are inferred from the type its result is to have, literals included.
interface Box<T> { v: T; f(x: T): void; }
declare function box<T>(x: T): Box<T>; declare function box2<T>(x: T | Box<T>): Box<T>; declare function boxs<T>(x: T[]): Box<T>;
declare function aw<T>(x: T): Box<Awaited<T>>;
const a: Box<"a" | "b"> = box("a"); const b: Box<[number, string]> = box([1, "a"]); const c: Box<{ k: "a" | "b" }> = box({ k: "a" }); const d: Box<string | number> = box(1); const e: Box<string[]> = box([]);
const a2: Box<"a" | "b"> = box2("a"); const b2: Box<[number, string]> = box2([1, "a"]); const c2: Box<{ k: "a" | "b" }> = box2({ k: "a" }); const d2: Box<string | number> = box2(1);
const a3: Box<"a" | "b"> = boxs(["a"]); const b3: Box<[number, string]> = boxs([[1, "a"]]); const c3: Box<{ k: "a" | "b" }> = boxs([{ k: "a" }]); const d3: Box<string | number> = boxs([1]);
const a4: Box<"a" | "b"> = aw("a"); const b4: Box<[number, string]> = aw([1, "a"]); const c4: Box<{ k: "a" | "b" }> = aw({ k: "a" }); const d4: Box<string | number> = aw(1);
const z1: Box<"a" | "b"> = box("c"); const z2: Box<"a" | "b"> = box(1); const z3: Box<{ k: "a" }> = box({ k: "b" }); const z4: Box<[number, string]> = box([1, 2]);
function fa(): Box<"a" | "b"> { return box("a"); } const fb = (): Box<[number, string]> => box([1, "a"]); async function fc(): Promise<Box<"a">> { return box("a"); }
const w: Box<string> = box<"a">("a"); let u = box("a"); let t: null = u;
async function fc(): Promise<Box<"a">> { return box("a"); }
async function fd(): Promise<Box<"a">> { const x: Box<"a"> = await box("a"); return x; }
const fe = async (): Promise<Box<"a">> => box("a");
const ff = async (): Promise<Box<"a">> => { return box("a"); };
async function fg(): Promise<Box<"a">> { return { v: "a", f() {} }; }
declare const p: Promise<void>;
type D = "x" | "y"; interface I { name: "test" }
const g1: Promise<D> = p.then(() => "x"); const g2: Promise<I> = p.then(() => ({ name: "test" })); const g3: Promise<D> = p.then(() => { return "y"; });
function g4(): Promise<D> { return p.then(() => { return "x"; }); }
const g5: Promise<D> = p.then(() => "z"); async function g6(): Promise<D> { return p.then(() => "x"); }
