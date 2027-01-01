// skip-typecheck
// A generator suspended inside a finally block keeps the return or throw that
// waits for the block to itself: the caller's own try/finally must not see it,
// and the step must leave no frame behind.
const out: string[] = [];
function* plain() { try { yield 1; } finally { yield 2; } }
function returned() {
  const it = plain();
  it.next();
  const r = JSON.stringify(it.return(9));
  return r + JSON.stringify(it.next()) + JSON.stringify(it.next());
}
out.push(returned());
function callerFinally() { const it = plain(); it.next(); it.return(9); try { return "mine"; } finally { out.push("f"); } }
out.push(callerFinally());
out.push("" + ["a"].map(() => { const it = plain(); it.next(); it.return(9); return 5; }));
function* throwing() { try { throw 7; } finally { yield 2; } }
function thrown() {
  const it = throwing();
  const a = it.next().value;
  let b = "";
  try { b = "x"; } finally { b += "y"; }
  try { it.next(); } catch (e) { return [a, b, e].join("/"); }
}
out.push("" + thrown());
function* inner() { try { yield 1; } finally { yield* plain(); } }
const it = inner(); it.next();
out.push([it.return(3), it.next(), it.next(), it.next()].map(r => r.value + ":" + r.done).join(" "));
// An error from a finally block reaches the nearest handler, past one native call only.
function* failing() { try { yield 1; } finally { throw "f"; } }
for (const how of ["return", "throw"]) {
  const g: any = failing(); g.next();
  out.push([1].map(() => { try { [1].map(() => g[how](0)); } catch (e) { return "caught " + e; } }).join());
}
out.join(", ");
// expect: {"value":2,"done":false}{"value":9,"done":true}{"done":true}, f, mine, 5, 2/xy/7, 1:false 2:false 3:true undefined:true, caught f, caught f
