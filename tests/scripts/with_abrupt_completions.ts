// skip-typecheck
// expect: ok
// #809: whatever runs when a name inside `with` is resolved, read, assigned or
// deleted (a getter or setter, a proxy's traps, Symbol.unscopables) may throw,
// and the program can catch it. The expected values are Node's.
var out = [];
function T(name, f) { var r; try { r = f(); } catch (e) { r = "! " + (e && e.name ? e.name + ": " + e.message : e); } out.push(name + " = " + (typeof r === "string" ? r : JSON.stringify(r))); }
var boom = function () { throw new TypeError("g"); };
var G = { get x() { return boom(); }, set x(v) { boom(); } };
var F = function (body) { return new Function("o", "v", "with (o) { " + body + " }"); };
T("get", function () { return F("return x")(G); });
T("get twice", function () { try { F("return x")(G); } catch (e) { } return F("return y")({ y: 2 }); });
T("typeof", function () { return F("return typeof x")(G); });
T("call", function () { return F("return x()")(G); });
T("set", function () { F("x = 1")(G); });
T("compound", function () { F("x += 1")(G); });
T("update", function () { F("x++")(G); });
T("delete", function () { var o = { x: 1 }; return F("return delete x")(o) + "" + ("x" in o); });
T("inner catch", function () { return F("try { return x } catch (e) { return 'in ' + e.message }")(G); });
T("getter catches itself", function () { return F("return x")({ get x() { try { null.q; } catch (e) { return "ok"; } } }); });
T("setter catches itself", function () { var s; F("x = 5")({ set x(v) { try { null.q; } catch (e) { s = v; } } }); return s; });
T("local get", function () { var x = 1; with (G) { return x; } });
T("local set", function () { var x = 1; with (G) { x = 2; } return x; });
T("local compound", function () { var x = 1; with (G) { x += 2; } return x; });
T("local update", function () { var x = 1; with (G) { x--; } return x; });
T("closure get", function () { var f; with (G) { f = function () { return x; }; } return f(); });
T("closure set", function () { var f; with (G) { f = function () { x = 2; }; } return f(); });
var P = function (h) { return new Proxy({ x: 1 }, h); };
["has", "get"].forEach(function (trap) {
  var h = {}; h[trap] = function () { boom(); };
  ["return x", "x = 1", "x += 1", "return typeof x", "return x()", "x++"].forEach(function (b) { T(trap + " trap: " + b, function () { return F(b)(P(h)); }); });
  T(trap + " trap local get", function () { var x = 1; with (P(h)) { return x; } });
  T(trap + " trap local set", function () { var x = 1; with (P(h)) { x = 2; } return x; });
});
T("set trap", function () { return F("x = 1")(P({ set: function () { boom(); } })); });
T("revoked", function () { var r = Proxy.revocable({ x: 1 }, {}); return F("v(); return x")(r.proxy, function () { }); });
T("revoked in body", function () { var r = Proxy.revocable({ x: 1, v: function () { r.revoke(); } }, {}); try { return F("v(); return x")(r.proxy); } catch (e) { return e.name; } });
T("unscopables getter", function () { var o = { x: 1 }; Object.defineProperty(o, Symbol.unscopables, { get: boom }); return F("return x")(o); });
T("unscopables getter set", function () { var o = { x: 1 }; Object.defineProperty(o, Symbol.unscopables, { get: boom }); return F("x = 2")(o); });
T("unscopables entry", function () { var o = { x: 1 }, u = {}; Object.defineProperty(u, "x", { get: boom }); o[Symbol.unscopables] = u; return F("return x")(o); });
T("nested proxy has", function () { return F("return x")(new Proxy(P({ has: boom }), {})); });
T("array", function () { return F("return length")([1, 2]); });
T("function", function () { return F("return name")(function zed() { }); });
T("map", function () { return F("return size")(new Map([[1, 2]])); });
T("string", function () { return F("return length")("abc"); });
T("same fn two scopes", function () { var f = function () { return this.n; }; var a = { f: f, n: "a" }, b = { f: f, n: "b" }; with (a) { with (b) { return f(); } } });
T("local fn this", function () { "no"; var f = function () { return this === undefined || this === globalThis; }; with ({ f2: 1 }) { return f(); } });
T("new global", function () { F("zork = 3")({}); var r = typeof zork + globalThis.zork; delete globalThis.zork; return r; });
T("own new", function () { var o = {}; F("zork2 = 3")(o); var r = JSON.stringify(o) + typeof zork2; delete globalThis.zork2; return r; });
T("missing", function () { return F("return nope")({}); });
var log = []; var L = function (t) { return new Proxy(t, { has: function (t, k) { log.push("has " + String(k)); return Reflect.has(t, k); }, get: function (t, k, r) { log.push("get " + String(k)); return Reflect.get(t, k, r); }, set: function (t, k, v, r) { log.push("set " + String(k)); t[k] = v; return true; }, deleteProperty: function (t, k) { log.push("del " + String(k)); return delete t[k]; } }); };
T("delete proxy", function () { var t = { x: 1 }; var r = F("return delete x")(L(t)); return r + "" + ("x" in t); });
T("delete throws", function () { return F("return delete x")(P({ deleteProperty: boom })); });
T("delete inherited", function () { return F("return delete toString")({}); });
T("delete unscopable", function () { var o = { x: 1 }; o[Symbol.unscopables] = { x: true }; var r = F("return delete x")(o); return r + "" + ("x" in o); });

T("finally get", new Function("return function () { with ({ get x() { throw 'w'; } }) { try { return x; } finally { out.push('f'); } } }")());
T("finally set", new Function("return function () { with ({ set x(v) { throw 'w'; } }) { try { x = 1; } finally { out.push('f'); } } }")());
T("finally has", new Function("return function () { with (new Proxy({}, { has: function () { throw 'w'; } })) { try { x = 1; } finally { out.push('f'); } } }")());
T("finally unscopables", new Function("return function () { with ({ x: 1, get [Symbol.unscopables]() { throw 'u'; } }) { try { return x; } finally { out.push('f'); } } }")());
var want = [
  "get = ! TypeError: g",
  "get twice = 2",
  "typeof = ! TypeError: g",
  "call = ! TypeError: g",
  "set = ! TypeError: g",
  "compound = ! TypeError: g",
  "update = ! TypeError: g",
  "delete = truefalse",
  "inner catch = in g",
  "getter catches itself = ok",
  "setter catches itself = 5",
  "local get = ! TypeError: g",
  "local set = ! TypeError: g",
  "local compound = ! TypeError: g",
  "local update = ! TypeError: g",
  "closure get = ! TypeError: g",
  "closure set = ! TypeError: g",
  "has trap: return x = ! TypeError: g",
  "has trap: x = 1 = ! TypeError: g",
  "has trap: x += 1 = ! TypeError: g",
  "has trap: return typeof x = ! TypeError: g",
  "has trap: return x() = ! TypeError: g",
  "has trap: x++ = ! TypeError: g",
  "has trap local get = ! TypeError: g",
  "has trap local set = ! TypeError: g",
  "get trap: return x = ! TypeError: g",
  "get trap: x = 1 = ! TypeError: g",
  "get trap: x += 1 = ! TypeError: g",
  "get trap: return typeof x = ! TypeError: g",
  "get trap: return x() = ! TypeError: g",
  "get trap: x++ = ! TypeError: g",
  "get trap local get = ! TypeError: g",
  "get trap local set = ! TypeError: g",
  "set trap = ! TypeError: g",
  "revoked = 1",
  "revoked in body = TypeError",
  "unscopables getter = ! TypeError: g",
  "unscopables getter set = ! TypeError: g",
  "unscopables entry = ! TypeError: g",
  "nested proxy has = ! TypeError: g",
  "array = 2",
  "function = zed",
  "map = 1",
  "string = 3",
  "same fn two scopes = b",
  "local fn this = true",
  "new global = number3",
  "own new = {}number",
  "missing = ! ReferenceError: nope is not defined",
  "delete proxy = truefalse",
  "delete throws = ! TypeError: g",
  "delete inherited = true",
  "delete unscopable = truetrue",
  "f",
  "finally get = ! w",
  "f",
  "finally set = ! w",
  "finally has = ! w",
  "f",
  "finally unscopables = ! u",
];
var wrong = want.filter(function (w, i) { return w !== out[i]; }).map(function (w) { return out[want.indexOf(w)] + " (want " + w + ")"; });
wrong.length || out.length !== want.length ? wrong.join("; ") || "length" : "ok";
