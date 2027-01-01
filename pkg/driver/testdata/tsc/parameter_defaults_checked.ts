// Defaults against annotations and contextual types
function f({ a }: { a: number }, b: number = a) { return b; }
function g([a]: number[], b: number = a) { return b; }
const h = ({ a }: { a: number }, b: string = a) => b;
const o = { m({ a }: { a: number }, b: string = a) { return b; } };
class C { m({ a }: { a: number }, b: string = a) { return b; } constructor({ z }: { z: number }, q: string = z) {} }
type H = { on(x: number, y?: string): void };
const hh: H = { on(x = "a", y = 1) { const s: string = x; } };
const hp: H = { on: (x = "a", y = 1) => { const s: string = x; } };
function un(a = nope) {}
function t(this: Date, a: number, b: string = 1) {}

