// skip-typecheck
// expect: body1,gfin,catch|c:B|brk:RET|brk2:TypeError|r=7
const log = [];
async function* g() { try { yield 1; yield 2; } finally { await null; log.push("gfin"); } }
try {
  for await (const x of g()) { log.push("body" + x); throw new Error("x"); }
} catch (e) { log.push("catch"); }
const badIter = { [Symbol.asyncIterator]() { return {
  next() { return Promise.resolve({ value: 1, done: false }); },
  return() { return Promise.reject(new Error("RET")); } }; } };
const nonObj = { [Symbol.asyncIterator]() { return {
  next() { return Promise.resolve({ value: 1, done: false }); },
  return() { return Promise.resolve(5); } }; } };
const out = [log.join()];
try { for await (const x of badIter) { throw new Error("B"); } } catch (e) { out.push("c:" + e.message); }
try { for await (const x of badIter) { break; } } catch (e) { out.push("brk:" + e.message); }
try { for await (const x of nonObj) { break; } } catch (e) { out.push("brk2:" + e.constructor.name); }
async function r() { for await (const x of g()) { return 7; } }
out.push("r=" + (await r()));
out.join("|");
