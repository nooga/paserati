function o() { const r = f(); function f() { return E.A; } enum E { A = 1 } const s: string = f(); return r; }
function p() { const g = () => E2.B; enum E2 { B = "b" } return g(); }
function q() { class C { m() { return E3.C; } } enum E3 { C } return new C().m(); }
if (true) { const h = () => E4.D; enum E4 { D = 4 } h(); }
namespace N { export function f() { return E5.E; } enum E5 { E = 5 } }
function u() { const v: E6 = E6.A; enum E6 { A } return v; }
function w() { const t: Later = Later.A; function k(x: Later): Later.B { return Later.B; } enum Later { A, B } k(Later.A); const z: string = k(1); }
export {};
function dup() { enum E { A = 1, A = 2 } enum E { B = "x".length } return E.B; }
function loop(xs: number[]) { let r: number | null = null; for (const x of xs) { const g = () => K.A; enum K { A = 1, B } if (x > K.B) continue; r = g(); } while (r) { enum K { Z } r = K.Z; const s: string = K.Z; } return r; }
function two() { enum E { A } { const f = () => E.B; enum E { B } f(); } return E.B; }
function constE() { const v = C.Q; const enum C { Q = 1 } return v; }
enum Outer { A } function sh() { const k = () => Outer.B; enum Outer { B } return k(); } const bad: string = sh();
switch (1 as number) { case 1: const z = () => S.A; enum S { A } z(); }
function gen<T>(x: T) { function inner(k: P): T { return k === P.A ? x : x; } enum P { A, B } inner(P.B); inner("q"); return inner; }
