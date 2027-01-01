const ST = { A: "a", B: "b" } as const; declare const ty: string; type M = { type: "a" | "b" };
function n1(): M { if (ty === ST.A || ty === ST.B) { return { type: ty }; } throw 1; }
function n2(): M { if (ty === "a" || ty === "b") { return { type: ty }; } throw 1; }
function n3(): M { if (ty === ST.A) { return { type: ty }; } throw 1; }
function n4(): M { switch (ty) { case ST.A: case ST.B: return { type: ty }; } throw 1; }
function n5(): M { switch (ty) { case "a": return { type: ty }; } throw 1; }
function n6(): "a" { if (ty === ST.A) { return ty; } throw 1; }
function n7(): "a" { const k = "a"; if (ty === k) { return ty; } throw 1; }
declare const any: any; interface D { a: 1 }
const d1 = Object.values(any).find((v): v is D => Boolean(v)); if (d1) { const x: D = d1; } const d2: D | undefined = Object.values(any).find((v): v is D => Boolean(v));
declare const un: unknown[]; const d3: D | undefined = un.find((v): v is D => Boolean(v)); const d4: D[] = Object.values(any).filter((v): v is D => Boolean(v));
type R = { s?: boolean; g: number }; declare const RU: { [k: string]: { m?: R; b?: R } };
for (const [cue, r] of Object.entries(RU)) { for (const st of [r.m, r.b]) { if (!st || st.s) continue; st.g.toFixed(); } }
for (const st of [RU.a.m, RU.b.b]) { if (!st || st.s) continue; st.g.toFixed(); } for (const st of [RU.a.m, RU.b.b]) { if (!st) continue; st.g.toFixed(); }
type Line = [string] | [string, string]; declare const ls: Line[]; const c7 = ls.concat(["a", "b"], [["a"]]); const c8 = ls.concat([["a"]], [["b"]]); const c9 = ls.concat(["a", "b"], ["c"]);
