// Enums of one name in different scopes are different enums.
// expect: 1 2 1 0 | y | 3 X 4 6 | 16 q6 q outer | 8 11 0
enum D { X = 0 }
enum Q { A = "outer" }
const top0 = () => D.X;
function one() { enum D { X = 1 } return () => D.X; }
function two() { enum D { X = 2 } return () => D.X; }
function late() { const r = inner(); function inner() { return 1; } enum E { Y = "y" } function after() { return E.Y; } return after(); }
const a = one(), b = two();
const blocks: unknown[] = [];
{ enum D { X = 3 } const f = () => D.X; blocks.push(f(), D[3]); }
if (true) { enum D { X = 4 } blocks.push(D.X); }
for (let i = 0; i < 1; i++) { enum D { X = 5, Y = X + 1 } blocks.push(D.Y); }
namespace N { enum D { X = 6 } export function f() { return D.X + P.A; } enum P { A = 10 } export enum Q { A = "q" } export const r = () => Q.A + D.X; }
class T { m() { enum D { X = 8 } return [1].map(() => D.X)[0]; } }
function* gen() { enum D { X = 11 } yield D.X; }
[[a(), b(), a(), top0()].join(" "), late(), blocks.join(" "), [N.f(), N.r(), N.Q.A, Q.A].join(" "), [new T().m(), [...gen()][0], D.X].join(" ")].join(" | ");
