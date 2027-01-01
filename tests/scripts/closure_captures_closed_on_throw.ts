// skip-typecheck
// #814: a frame that ends with an exception closes what its closures
// captured, however it ends: async functions, generators, async generators,
// return() and throw(), and errors that cross native calls. Each closure below
// reads a local of a call that is over, after other calls reused its registers.
const bad = [];
function busy(a, b, c, d) { const x = a, y = b, z = c, w = d; return d > 0 ? busy(a, b, c, d - 1) : x + y + z + w; }
function churn() { busy(1, 2, 3, 20); [1,2].map(x => busy(x, 2, 3, 5)); }
const keep = {};
async function a1() { const e = { a: 1 }; keep.asyncThrow = () => typeof e; throw e; }
async function a2() { await 0; const e = { a: 1 }; keep.asyncThrowAfterAwait = () => typeof e; throw e; }
async function a3() { const e = { a: 1 }; keep.awaitReject = () => typeof e; await Promise.reject(e); }
async function a4() { const e = { a: 1 }; keep.asyncNative = () => typeof e; [1].map(() => { throw e; }); }
async function a5() { const e = { a: 1 }; keep.asyncFinally = () => typeof e; try { throw e; } finally { await 0; } }
async function a6() { const e = { a: 1 }; keep.asyncRet = () => typeof e; return 1; }
async function a7(p = {a:1}, q = (keep.paramThrow = () => typeof p, (() => { throw p; })())) { }
async function a8() { const e = { a: 1 }; keep.asyncCallee = () => typeof e; function inner() { const f = {b:1}; keep.asyncCalleeInner = () => typeof f; throw f; } inner(); }
async function a9() { const e = { a: 1 }; keep.awaitThenCallee = () => typeof e; await 0; (function () { const f = {b:1}; keep.awaitThenCalleeInner = () => typeof f; throw f; })(); }
function* g1() { const e = { a: 1 }; keep.genThrow = () => typeof e; throw e; }
function* g2() { const e = { a: 1 }; keep.genThrowAfterYield = () => typeof e; yield 1; throw e; }
function* g3() { const e = { a: 1 }; keep.genReturn = () => typeof e; yield 1; yield 2; }
function* g4() { const e = { a: 1 }; keep.genThrowMethod = () => typeof e; yield 1; yield 2; }
function* g5() { const e = { a: 1 }; keep.genReturnFinally = () => typeof e; try { yield 1; } finally { yield 2; } }
function* g6() { const e = { a: 1 }; keep.genThrowFinally = () => typeof e; try { yield 1; } finally { busy(1,2,3,4); } }
function* g7() { const e = { a: 1 }; keep.genDelegate = () => typeof e; yield* g2b(); }
function* g2b() { const e = { a: 1 }; keep.genDelegateInner = () => typeof e; yield 1; throw e; }
function* g8() { const e = { a: 1 }; keep.genSuspended = () => typeof e; yield 1; }
function* g9(p = {a:1}, q = (keep.genParam = () => typeof p, (() => { throw p; })())) { }
async function* ag1() { const e = { a: 1 }; keep.agThrow = () => typeof e; throw e; }
async function* ag2() { const e = { a: 1 }; keep.agThrowAfterYield = () => typeof e; yield 1; throw e; }
async function* ag3() { const e = { a: 1 }; keep.agReturn = () => typeof e; yield 1; }
async function* ag4() { const e = { a: 1 }; keep.agThrowMethod = () => typeof e; yield 1; }
async function* ag5() { const e = { a: 1 }; keep.agAwaitReject = () => typeof e; yield 1; await Promise.reject(e); }
async function* ag6() { const e = { a: 1 }; keep.agFinally = () => typeof e; try { yield 1; } finally { await 0; } }
async function* ag7(p = {a:1}, q = (keep.agParam = () => typeof p, (() => { throw p; })())) { }
class C { constructor() { const e = { a: 1 }; keep.ctor = () => typeof e; throw e; } }
class D { x = (() => { const e = {a:1}; keep.field = () => typeof e; throw e; })(); }
function n1() { const e = { a: 1 }; keep.nativeThrow = () => typeof e; [1].forEach(() => { const f = { b: 1 }; keep.nativeThrowInner = () => typeof f; throw e; }); }
function n2() { const e = { a: 1 }; keep.getter = () => typeof e; return { get x() { const f = {c:1}; keep.getterInner = () => typeof f; throw e; } }.x; }
function n3() { const e = { a: 1 }; keep.nativeErr = () => typeof e; null.x; }
function n4() { const e = { a: 1 }; keep.nativeErr2 = () => typeof e; JSON.parse("{"); }
function n5() { const e = { a: 1 }; keep.forOf = () => typeof e; for (const x of g3()) { throw e; } }
function t(f) { try { f(); } catch {} churn(); }
function drain(f) { for (let i = 0; i < 4; i++) t(f); }
let count = 0;
{
  for (const f of [a1, a2, a3, a4, a5, a6, a7, a8, a9]) { try { await f(); } catch {} churn(); await 0; churn(); }
  t(() => [...g1()]); t(() => [...g2()]);
  t(() => { const g = g3(); g.next(); churn(); g.return(1); });
  t(() => { const g = g4(); g.next(); churn(); g.throw(1); });
  t(() => { const g = g5(); g.next(); churn(); g.return(1); churn(); g.next(); });
  t(() => { const g = g6(); g.next(); churn(); g.throw(1); });
  t(() => [...g7()]);
  t(() => { const g = g8(); g.next(); churn(); });
  t(() => g9());
  const at = async f => { try { await f(); } catch {} churn(); await 0; churn(); };
  await at(async () => { for await (const x of ag1()); });
  await at(async () => { for await (const x of ag2()) churn(); });
  await at(async () => { const g = ag3(); await g.next(); churn(); await g.return(1); });
  await at(async () => { const g = ag4(); await g.next(); churn(); await g.throw(1); });
  await at(async () => { for await (const x of ag5()) churn(); });
  await at(async () => { const g = ag6(); await g.next(); churn(); await g.return(1); });
  await at(async () => ag7());
  t(() => new C()); t(() => new D()); t(n1); t(n2); t(n3); t(n4); t(n5);
  churn();
  for (const k of Object.keys(keep)) { count++; if (keep[k]() !== "object") bad.push(k + " " + keep[k]()); }
}
count + " ok" + bad.map(b => ", " + b).join("");
// expect: 37 ok
