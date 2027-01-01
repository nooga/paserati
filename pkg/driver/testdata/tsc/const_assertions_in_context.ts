// An array written as const is mutable where its context wants it so.
type Mode = "a" | "b";
declare function f(m: Mode[], o?: {
	k: Mode[];
}): void;
declare function f2(m: [
	Mode,
	number
]): void;
f(["c"]);
f(["a", "c"] as const);
f(["c"] as const);
f([], { k: ["c"] as const });
f([], { k: ["c"] } as const);
f2(["c", 1] as const);
f2(["a", 1] as const);
const a: Mode[] = ["c"] as const;
const b: Mode[] = ["a", "c"] as const;
const c: [
	Mode,
	number
] = ["c", 1] as const;
const d: {
	m: Mode;
} = { m: "c" } as const;
function r(): Mode[] { return ["c"] as const; }
