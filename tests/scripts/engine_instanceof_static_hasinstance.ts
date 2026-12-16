// skip-typecheck
// expect: true,true,false,true,true
class W { static [Symbol.hasInstance](x) { return x === 1 || typeof x === "object"; } }
function G() {}
Object.defineProperty(G, Symbol.hasInstance, { value: () => false });
class P {}
// A native throw caught right before must not leak into the next instanceof.
let caught;
try { Number({ valueOf() { return {}; }, toString() { return {}; } }); } catch (e) { caught = e instanceof TypeError; }
[({}) instanceof W, 1 instanceof W, new G() instanceof G, new P() instanceof P, caught].join();
