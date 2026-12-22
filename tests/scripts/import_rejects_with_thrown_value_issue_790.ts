// import() rejects with the value the module threw, however deep it is
// no-typecheck
// expect: true true X,true true X,undefined,undefined

const outcome = (p) => p.then(() => "resolved", (reason) => reason);
globalThis.thrown790 = "error";
const direct = await outcome(import("./import_rejects_with_thrown_value_issue_790_helper.ts"));
const nested = await outcome(import("./import_rejects_with_thrown_value_issue_790_helper_via.ts"));
globalThis.thrown790 = "undefined";
const undef = await outcome(import("./import_rejects_with_thrown_value_issue_790_helper_undefined.ts"));
const again = await outcome(import("./import_rejects_with_thrown_value_issue_790_helper_undefined.ts"));
[
  ...[direct, nested].map((e) => [e instanceof Error, e === globalThis.error790, e.code].join(" ")),
  String(undef),
  String(again),
].join();
