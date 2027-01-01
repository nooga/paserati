// skip-typecheck
// expect: ok
// An exception inside code that an operator calls (valueOf, toString, a getter)
// belongs to that code when it catches it, and to the operator when it does
// not, whose own handler may be a finally block. Expected values are Node's.
var out = [];
function T(n, f) { var r; try { r = f(); } catch (e) { r = "! " + e; } out.push(n + " = " + r); }
var q = { valueOf() { try { null.q; } catch (e) { } return 5; }, toString() { try { null.q; } catch (e) { } return "1"; } };
T("caught inside", function () { return [q + 1, -q, `${q}`, q < 6, [1, 2][q], q == 5].join(); });
T("finally inside", function () { return { valueOf() { try { return 1; } finally { out.push("in"); } } } + 1; });
Object.defineProperty(globalThis, "gg", { configurable: true, get() { try { null.q; } catch (e) { } return 7; } });
T("global caught inside", function () { return gg; });
Object.defineProperty(globalThis, "gt", { configurable: true, get() { throw "gt"; }, set(v) { throw "st"; } });
T("global", function () { return gt; });
T("global typeof", function () { return typeof gt; });
T("global update", function () { gt++; });
T("global call", function () { return gt(); });
var bad = { valueOf() { throw "v"; }, toString() { throw "s"; } };
T("add", function () { try { return bad + 1; } finally { out.push("f1"); } });
T("neg", function () { try { return -bad; } finally { out.push("f2"); } });
T("tpl", function () { try { return `${bad}`; } finally { out.push("f3"); } });
T("idx", function () { try { return [1][bad]; } finally { out.push("f4"); } });
T("lt", function () { try { return bad < 1; } finally { out.push("f5"); } });
T("inst", function () { try { return 1 instanceof { get [Symbol.hasInstance]() { throw "h"; } }; } finally { out.push("f6"); } });
T("global finally", function () { try { return gt; } finally { out.push("f7"); } });
T("global set finally", function () { try { gt = 1; } finally { out.push("f8"); } });
function* gen() { try { yield 1; } catch (e) { yield "c" + e; } finally { yield "f"; } }
var it = gen(); it.next();
T("generator throw as valueOf", function () { try { return +{ valueOf: it.throw.bind(it, "z"), toString() { return "3"; } }; } finally { out.push(it.next().value); } });
delete globalThis.gg; delete globalThis.gt;
var want = [
  "caught inside = 6,-5,1,true,2,true",
  "in",
  "finally inside = 2",
  "global caught inside = 7",
  "global = ! gt",
  "global typeof = ! gt",
  "global update = ! gt",
  "global call = ! gt",
  "f1",
  "add = ! v",
  "f2",
  "neg = ! v",
  "f3",
  "tpl = ! s",
  "f4",
  "idx = ! s",
  "f5",
  "lt = ! v",
  "f6",
  "inst = ! h",
  "f7",
  "global finally = ! gt",
  "f8",
  "global set finally = ! st",
  "f",
  "generator throw as valueOf = 3",
];
var wrong = want.filter(function (w, i) { return w !== out[i]; }).map(function (w) { return out[want.indexOf(w)] + " (want " + w + ")"; });
wrong.length || out.length !== want.length ? wrong.join("; ") || "length" : "ok";
