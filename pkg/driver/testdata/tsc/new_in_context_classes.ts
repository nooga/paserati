// new of a generic class where a type is expected.
const s1: Set<"a" | "b"> = new Set(["a"]);
let s2: {
	r: Set<"a" | "b">;
} = { r: new Set(["a"]) };
function f(s: Set<"a" | "b">) { }
f(new Set(["a"]));
function g(): Set<"a" | "b"> { return new Set(["a"]); }
class C {
	s: Set<"a" | "b"> = new Set(["a"]);
	m: Map<string, "x" | "y"> = new Map([["k", "x"]]);
}
const h = (): Set<"a" | "b"> => new Set(["a"]);
const s3: Set<"a" | "b">[] = [new Set(["a"])];
const s4: Set<"a" | "b"> | undefined = new Set(["a"]);
const s5: ReadonlySet<"a" | "b"> = new Set(["a"]);
const s6: Set<"a" | "b"> = Math.random() > 1 ? new Set(["a"]) : new Set();
const p: Promise<"a" | "b"> = new Promise(r => r("a"));
const s7: Set<"a"> = new Set(["c"]);
s2 = { r: new Set(["a"]) };
s2.r = new Set(["a"]);
class Box<T> {
	constructor(public v: T) { }
}
const b1: Box<"a" | "b"> = new Box("a");
const b2: {
	b: Box<"a" | "b">;
} = { b: new Box("a") };
const b3: Box<number | string> = new Box(1);
const b4: {
	b: Box<number | string>;
} = { b: new Box(1) };
const b5: Box<"a" | "b">[] = [new Box("a"), new Box("c")];
const b6: Box<"a"[]> = new Box(["a"]);
const b7: Box<{
	k: "a";
}> = new Box({ k: "a" });
