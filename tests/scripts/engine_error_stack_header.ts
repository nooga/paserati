// skip-typecheck
// expect: Error: boom|TypeError: bad|Error|Error: x|true
function inner() { return new Error("boom").stack; }
const s1 = inner().split("\n");
const s2 = new TypeError("bad").stack.split("\n");
const o = {};
Error.captureStackTrace(o);
class MyErr extends Error {}
const s4 = new MyErr("x").stack.split("\n");
[s1[0], s2[0], o.stack.split("\n")[0], s4[0], s1[1].startsWith("    at inner")].join("|");
