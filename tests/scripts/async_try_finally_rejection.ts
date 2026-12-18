// expect: caught boom|caught b2|caught b3|caught b4|ok5|ag caught T3|gen T1
const out: string[] = [];
let log = "";
async function f() { try { await Promise.reject(new Error("boom")); } finally { log += "c"; } }
async function g() { try { return await Promise.reject(new Error("b2")); } finally { } }
async function h() { try { await Promise.reject(new Error("b3")); } finally { await 1; } }
async function k() { try { try { await Promise.reject(new Error("b4")); } finally { } } finally { } }
async function ok() { try { await 1; } finally { } return "ok5"; }
for (const fn of [f, g, h, k]) {
  try { await fn(); out.push("resolved"); } catch (e: any) { out.push("caught " + e.message); }
}
out.push(await ok());
async function* ag() { try { await Promise.reject(new Error("T3")); } finally { } }
try { await ag().next(); out.push("ag BAD"); } catch (e: any) { out.push("ag caught " + e.message); }
function* gen() { try { yield 1; } finally { } }
const it = gen(); it.next();
try { it.throw(new Error("T1")); out.push("gen BAD"); } catch (e: any) { out.push("gen " + e.message); }
out.join("|");
