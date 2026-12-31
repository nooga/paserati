// A getter whose type comes from itself is any, and so is a variable its own
// initializer reads: tsc reports each once, where it is declared.
const d = { get x() { return d.x; } };
const e = { get x() { return e.y; }, get y() { return e.x; } };
const p = { get a() { return p.a + 1; } };
const g = { a: g };
const h = { a: h.b, b: 1 };
const n = [n];
d.x.anything;
g.anything;

// an annotation ends the circle
const f = { get x(): number { return f.y; }, get y() { return f.x; } };
f.y.nope;

// Joining the variable with another type reads its members, up to the first
// of a literal type; a spread in the literal reads them all.
const j1 = { v: 1, get x() { return Math.random() > 0.5 ? j1 : null; } };
const j2 = { v: 1, get x() { if (Math.random() > 0.5) return j2; return 1; } };
const j3 = { v: 1, get x() { return [j3, null]; } };
const j4 = { k: "a" as const, get x() { return Math.random() > 0.5 ? j4 : 1; } };
j4.x.nope;
const j5 = { v: 1, get x() { return Math.random() > 0.5 ? j5 : j5; } };
j5.x.v.nope;
const s1 = { ...{ z: 1 }, get x() { return s1; } };
s1.anything;
const s2 = { ...{ z: 1 }, get x(): number { return s2.z; } };
s2.x.nope;
const s3 = { ...{ z: 1 }, get x() { console.log(s3); return 1; } };
s3.x.nope;
