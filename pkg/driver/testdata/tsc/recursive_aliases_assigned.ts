// What is assigned to a member typed by its own alias is checked.
export {};
type Tree = null | {
	left: Tree;
	value: number;
};
const a: Tree = { left: { left: null, value: "" }, value: 1 };
let b: Tree;
b = { left: { left: null, value: "" }, value: 1 };
let c: Tree = null;
c = { left: 5, value: 1 };
type T2 = {
	left?: T2;
	value: number;
};
const d: T2 = { left: { value: "" }, value: 1 };
function f(t: T2) { }
f({ left: { value: "" }, value: 1 });
f({ left: { left: { value: true }, value: 2 }, value: 1 });
const s = { left: { value: "" }, value: 1 };
f(s);
