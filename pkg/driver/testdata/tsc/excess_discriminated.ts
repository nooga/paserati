// Excess properties of rest arguments, and against the member of a union a literal selects.
export {};
declare function r1(...a: {
	a?: number;
}[]): void;
r1({ a: "x" });
r1({ b: 1 });
declare function r2<T>(x: T, ...a: Partial<T>[]): void;
r2({ a: 1 }, { a: "x" });
r2({ a: 1 }, { b: "x" });
interface S {
	count: number;
	user: string;
}
declare function r3(p: Partial<S> | ((s: S) => Partial<S>)): void;
r3({ cnt: 1 });
r3({ count: "" });
type A = {
	type: "add";
	text: string;
} | {
	type: "tog";
	id: number;
};
declare function r4(a: A): void;
r4({ type: "add", id: 1 });
r4({ type: "add", text: 1 });
r4({ type: "zzz" });
type B = {
	a: number;
} | string;
declare function r5(a: B): void;
r5({ a: "" });
r5({ b: 1 });
const v: B = { a: "" };
const w: A = { type: "add", id: 1 };
const f1: () => void = { a: 1 };
const f2: A = { type: "add", text: "", id: 1 };
const f3: (() => void) | {
	a: number;
} = { a: 1, b: 2 };
r4({ type: "add", text: "", id: 1 });
r1({ a: 1, b: 2 });
const k = "add" as "add" | "tog";
const f4: A = { type: k, text: "", id: 1 };
let q: A = { type: "tog", id: 1 };
q = { type: "add", text: "", id: 1 };
