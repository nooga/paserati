// import() of a module whose top level waits returns a pending promise
// no-typecheck
// expect: before,start,after,open,end 5,ns 5

globalThis.log791 = ["before"];
let open;
globalThis.gate791 = new Promise((resolve) => (open = resolve));
const pending = import("./import_pending_module_issue_791_helper.ts").then((ns) => log791.push("ns " + ns.v));
await 0;
await 0;
log791.push("after");
await 0;
log791.push("open");
open(5);
await pending;
log791.join(",");
