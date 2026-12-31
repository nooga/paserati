// A constant that holds a test narrows only what cannot change.
type U = { kind: "foo"; foo: string } | { kind: "bar"; bar: number };
function a(obj: U) { const isFoo = obj.kind === "foo"; if (isFoo) obj.foo; else obj.bar; }
function b(obj: U) { const isFoo: boolean = obj.kind === "foo"; if (isFoo) obj.foo; else obj.bar; }
function c(outer: { readonly obj: U }) { const isFoo = outer.obj.kind === "foo"; if (isFoo) outer.obj.foo; else outer.obj.bar; }
function d(outer: { obj: U }) { const isFoo = outer.obj.kind === "foo"; if (isFoo) outer.obj.foo; else outer.obj.bar; }
function e(obj: { x: string | number }) { const isS = typeof obj.x === "string"; if (isS) { const s: string = obj.x; } }
function f(obj: { readonly x: string | number }) { const isS = typeof obj.x === "string"; if (isS) { const s: string = obj.x; } }
function h(obj: [string | number], ro: readonly [string | number]) { const i = typeof obj[0] === "string"; if (i) { const s: string = obj[0]; } const j = typeof ro[0] === "string"; if (j) { const s: string = ro[0]; } }
class K { readonly a: string | number = 1; b: string | number = 1; m() { const p = typeof this.a === "string"; if (p) { const s: string = this.a; } const q = typeof this.b === "string"; if (q) { const s: string = this.b; } } }
