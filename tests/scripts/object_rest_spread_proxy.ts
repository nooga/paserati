// no-typecheck
// Object rest and spread over a Proxy go through its ownKeys /
// getOwnPropertyDescriptor / get traps, skip excluded and non-enumerable
// keys without querying them, and copy symbol keys.
var log = [];
var s = Symbol("s");
var p = new Proxy({}, {
  ownKeys() { return ["a", "0", s, "hidden"]; },
  getOwnPropertyDescriptor(t, k) { log.push(String(k)); return { value: 1, enumerable: k !== "hidden", configurable: true }; },
  get(t, k) { return "v" + String(k); },
});
var { 0: zero, ...rest } = p;
var spread = { ...p };
[log.join(","), Object.keys(rest).join(","), rest[s], spread[s], spread.a].join("|");

// expect: a,Symbol(s),hidden,a,0,Symbol(s),hidden|a|vSymbol(s)|vSymbol(s)|va
