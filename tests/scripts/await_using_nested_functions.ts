// skip-typecheck
// #754: `using` / `await using` inside a function that sits in an expression
// (an IIFE, an object-literal method, a callback) is disposed at scope exit.
const log: string[] = [];
const res = (n: string) => ({
  [Symbol.asyncDispose]() { log.push("async " + n); },
  [Symbol.dispose]() { log.push("sync " + n); },
});
{ using a = res("block"); }
await (async () => { { await using b = res("iife-block"); } log.push("after"); })();
await (async () => { await using c = res("iife-body"); })();
const o = { async m() { await using d = res("method"); } };
await o.m();
[1].forEach(() => { using e = res("callback"); });
log.join(",");
// expect: sync block,async iife-block,after,async iife-body,async method,sync callback
