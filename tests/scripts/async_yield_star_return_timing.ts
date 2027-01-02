// The value that an inner return() gives is not awaited again.
// expect: 0,1,2,inner return,3,4,5,7 true,6,7,8,9

const log: unknown[] = [];
const inner: any = {
  [Symbol.iterator]() { return this; },
  next() { return { value: 1, done: false }; },
  return(v: any) { log.push("inner return"); return { value: v, done: true }; },
};
async function* g(): AsyncGenerator<any, any, any> { yield* inner; }
async function ticks() { for (let i = 0; i < 10; i++) { await 0; log.push(i); } }

const it = g();
const other = ticks();
it.next();
const r = it.return(7).then((r) => log.push(r.value + " " + r.done));
await Promise.all([other, r]);
log.join();
