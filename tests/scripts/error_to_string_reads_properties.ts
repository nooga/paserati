// Error.prototype.toString reads name and message as ordinary properties (#815).
// The expected value is what Node prints.
// skip-typecheck
// expect: "Custom: text" | "Custom: text" | "Custom: text" | "N" | "Error: null" | "obj: 1,2" | "" | "m" | "n" | ! 1 | ! 2 | ! 3 | ! TypeError | ! TypeError | "name: message" | ["name","str name","message","str message"] | "fn" | "Error" | "Arr" | "M: x" | "recv" | ! TypeError | ! TypeError | ! TypeError | "TypeError [ERR_X]: bad" | "caught: m" | "kept"
const out = [], log = f => { try { out.push(JSON.stringify(f())); } catch (e) { out.push("! " + (e && e.name ? Object.prototype.hasOwnProperty.call(e, "name") ? "own" : e.constructor.name : String(e))); } };
const ts = Error.prototype.toString;
class E extends Error { get name() { return "Custom"; } get message() { return "text"; } }
log(() => String(new E())); log(() => `${new E()}`); log(() => new E() + "");
log(() => ts.call({ get name() { return "N"; }, get message() { return undefined; } }));
log(() => ts.call({ get name() { return undefined; }, message: null }));
log(() => ts.call({ name: { toString() { return "obj"; } }, message: [1, 2] }));
log(() => ts.call({ name: "", message: "" })); log(() => ts.call({ name: "", message: "m" })); log(() => ts.call({ name: "n", message: "" }));
log(() => ts.call({ get name() { throw 1; } })); log(() => ts.call({ get message() { throw 2; } }));
log(() => ts.call({ name: { toString() { throw 3; } } })); log(() => ts.call({ name: Symbol("x") })); log(() => ts.call({ message: Symbol("x") }));
const order = [];
log(() => ts.call(new Proxy({}, { get(t, k) { order.push(k); return { toString() { order.push("str " + k); return k; } }; } }))); log(() => order);
log(() => ts.call(Object.assign(() => {}, { message: "fn" }))); log(() => ts.call([])); log(() => ts.call(Object.assign([], { name: "Arr" })));
log(() => ts.call(Object.assign(new Map(), { name: "M", message: "x" })));
log(() => ts.call(Object.create({ get name() { return this.n; } }, { n: { value: "recv" } })));
log(() => ts.call(1)); log(() => ts.call(undefined)); log(() => ts.call("s"));
class V extends TypeError { #c = "ERR_X"; get name() { return `TypeError [${this.#c}]`; } }
log(() => String(new V("bad")));
class F extends Error { get name() { try { null.x; } catch { return "caught"; } } }
log(() => String(new F("m"))); let after = "kept"; log(() => after);
out.join(" | ");
