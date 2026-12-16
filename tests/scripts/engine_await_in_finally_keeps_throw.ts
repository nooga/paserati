// skip-typecheck
// expect: c:E1,fin1,c:E2,ret:7,fin3
const log = [];
async function f1() { try { throw new Error("E1"); } finally { await null; log.push("fin1"); } }
async function other() { try { await null; } finally { log.push("o"); } }
async function f2() { try { throw new Error("E2"); } finally { other(); await null; await null; } }
async function f3() { try { return 7; } finally { await null; log.push("fin3"); } }
const out = [];
for (const f of [f1, f2]) {
  try { await f(); out.push("noerr"); } catch (e) { out.push("c:" + e.message); }
  if (f === f1) out.push(log.shift());
}
out.push("ret:" + (await f3()));
out.push(log.filter((x) => x !== "o").pop());
out.join();
