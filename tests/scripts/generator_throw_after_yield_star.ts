// throw() and return() go to the generator itself once its yield* is over.
// expect: r9,caught E,3|4,true,fin|5,true,late,0

const log: unknown[] = [];
function inner() {
  let i = 0;
  const it: any = {
    [Symbol.iterator]() { return it; },
    next() { return i++ < 1 ? { value: 1, done: false } : { value: 9, done: true }; },
    throw() { log.push("inner throw"); return { value: 0, done: true }; },
    return() { log.push("inner return"); return { value: 0, done: true }; },
  };
  return it;
}
function* g(): Generator<any, any, any> {
  const r = yield* inner();
  log.push("r" + r);
  try { yield 2; } catch (e) { log.push("caught " + e); } finally { fin = "fin"; }
  yield 3;
}
let fin = "";
let q = g();
q.next(); q.next();
log.push(q.throw("E").value);
fin = "";
const first = log.join();
q = g();
q.next(); q.next();
const r = q.return(4);

// Also when it has ended.
function* h(): Generator<any, any, any> { yield* inner(); }
q = h();
q.next(); q.next();
log.length = 0;
const r2 = q.return(5);
let late: unknown;
try { q.throw("late"); } catch (e) { late = e; }
first + "|" + [r.value, r.done, fin].join() + "|" + [r2.value, r2.done, late, log.length].join();
