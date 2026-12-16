// skip-typecheck
// expect: MyErr: x|Error: y|N: b|Error: a|Late: lm|P:Z:m|custom|get,set,false,true|boom|G: m 1|m|Error|X: m|frames 1|undefined
// error.stack is an own accessor whose string is built on the first read, as
// in V8 (each expectation was checked against Node v26.3.0).
const h = (s) => s.split("\n")[0];
const out = [];

class MyErr extends Error { constructor(m) { super(m); this.name = "MyErr"; } }
out.push(h(new MyErr("x").stack)); // name assigned after super() is seen
class E2 extends Error {}
out.push(h(new E2("y").stack));

const e3 = new Error("a"); e3.name = "N"; e3.message = "b";
out.push(h(e3.stack)); // changed before the first read
const e4 = new Error("a"); e4.stack; e4.name = "N"; e4.message = "b";
out.push(h(e4.stack)); // the first read is cached

const o = {}; Error.captureStackTrace(o); o.name = "Late"; o.message = "lm";
out.push(h(o.stack));

Error.prepareStackTrace = (err) => "P:" + err.name + ":" + err.message;
const e5 = new Error("m"); e5.name = "Z";
out.push(e5.stack); // prepareStackTrace also runs on first read
Error.prepareStackTrace = undefined;

const e6 = new Error("m"); e6.stack = "custom"; e6.name = "X";
out.push(e6.stack);

const d = Object.getOwnPropertyDescriptor(new Error("m"), "stack");
out.push([typeof d.get === "function" ? "get" : "-", typeof d.set === "function" ? "set" : "-", d.enumerable, d.configurable].join());

// A throwing name getter throws from the read and caches nothing.
const e7 = new Error("m");
Object.defineProperty(e7, "name", { get() { throw new Error("boom"); }, configurable: true });
try { e7.stack; out.push("no throw"); } catch (err) { out.push(err.message); }

let reads = 0;
const e8 = new Error("m");
Object.defineProperty(e8, "name", { get() { reads++; return "G"; } });
e8.stack; out.push(h(e8.stack) + " " + reads);

const e9 = new Error("m"); e9.name = "";
out.push(h(e9.stack));
out.push(h(new Error("").stack));

const src = new RangeError("m"); src.name = "X";
out.push(h(structuredClone(src).stack));

Error.stackTraceLimit = 1;
function deep() { return new Error("d"); }
const e10 = deep();
Error.stackTraceLimit = 10;
out.push("frames " + e10.stack.split("\n").filter((l) => l.startsWith("    at ")).length);

out.push(String(Object.getOwnPropertyDescriptor(new Error("m"), "stack").get.call({})));
out.join("|");
