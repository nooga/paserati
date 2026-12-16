// skip-typecheck
// #755: closures created by a generator keep their sibling bindings after the
// generator has completed, returned or thrown.
const out: string[] = [];
let later: any;
function* gen() {
  function a() { return b(); }
  function b() { return "ok"; }
  later = a;
  yield 1;
}
const g1 = gen(); g1.next(); out.push("suspended " + later()); g1.next();
out.push("completed " + later());
const g2 = gen(); g2.next(); g2.return(undefined);
out.push("returned " + later());

let get: any, set: any;
function* counter() {
  let n = 0;
  get = () => n; set = (v: number) => { n = v; };
  try { yield n; n++; yield n; } finally { n += 10; }
}
const c = counter(); c.next(); c.return(undefined);
out.push("finally " + get()); set(5); out.push("set " + get());
const c2 = counter(); c2.next();
try { c2.throw(new Error("x")); } catch (e) { out.push("threw " + get()); }

let later2: any;
async function* agen() {
  const b = () => "const ok";
  later2 = () => b();
  yield 1;
}
const i = agen(); await i.next(); await i.return(undefined);
out.push("async returned " + later2());
const j = agen(); await j.next(); await j.next();
out.push("async completed " + later2());
out.join(", ");
// expect: suspended ok, completed ok, returned ok, finally 10, set 5, threw 10, async returned const ok, async completed const ok
