// skip-typecheck
// expect: true,3,true,false,false
function f() {}
let got;
Object.defineProperty(f, "x", { get() { return 1; }, set(v) { got = v; } });
const r1 = Reflect.set(f, "x", 3);
const p = {};
[r1, got, Reflect.set(f, "prototype", p) && f.prototype === p, Reflect.set(f, "name", "q"), Reflect.set(class {}, "prototype", 1)].join();
