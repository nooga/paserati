// skip-typecheck
// expect: false,true,true,1
const list = [1];
const e = new AggregateError(list, "m");
const d = Object.getOwnPropertyDescriptor(e, "errors");
[d.enumerable, d.writable && d.configurable, e.errors !== list, e.errors[0]].join();
