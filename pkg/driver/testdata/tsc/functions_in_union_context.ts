// Methods and functions whose expected type is a function or a map of them.
interface D { nope0: number; value: string }
type Fn = (d: D, h: { x: number }) => void;
type P = { name: string; On?: Fn; Decl?: Fn | { [prop: string]: Fn } };
const p1: P = { name: "x", On(d) { d.nope; }, Decl(d, h) { d.nope; h.nope; d.value.toFixed(); } };
const p2: P = { name: "x", Decl: d => { d.nope; } };
const p3: P = { name: "x", Decl: { a(d) { d.nope; }, b: d => d.nope } };
const p4: P = { name: "x", Decl: function (d) { d.nope; } };
type Q = Fn | { [prop: string]: Fn };
const q1: Q = d => d.nope; const q2: Q = { a: d => d.nope }; const q3: Q = function (d) { d.nope; };
type R1 = Fn | { [prop: string]: (n: number) => void } | undefined; const r1: { m: R1 } = { m(d) { d.nope; } }; const r2: { m: R1 } = { m: { z(n) { n.nope; } } };
