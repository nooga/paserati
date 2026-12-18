// expect: ok
function esc(s: string): string { return s; }
function f1(d: string, js: boolean) { return js ? esc(d) : "/" + esc(d); }
function f2(d: string, js: boolean) { return js ? esc(d) : esc(d) + "/"; }
function f3(d: string, js: boolean) { return js ? esc(d) : "(" + esc(d) + ")"; }
function f4(d: number, js: boolean) { return js ? esc("x") : 10 * (d + 1) - Number(d); }
function f5(d: string, a: boolean, b: boolean) { return a ? esc(d) : b ? esc(d) : "#" + esc(d); }
function f6(d: string, js: boolean) { return js ? esc(d) : `<${esc(d)}>`; }
function f7(d: string, js: boolean) { return js ? esc(d) : [esc(d), esc(d)].join("-"); }
function f8(d: string[], js: boolean) { return js ? esc("x") : "/" + esc.apply(null, d as any); }
function f9(d: string, js: boolean) { return js ? esc(d) : "x" === "x" && "/" + esc(d); }
function f10(d: string, js: boolean) { return js ? esc(d) : (esc("a"), "/" + esc(d)); }
function f11(d: string, js: boolean) { return js ? esc(d) : "/" + (d as any).trim(); }
function f12(d: number, js: boolean) { return js ? esc("x") : -Number(d) + 1; }
function f13(d: number, js: boolean) { return js ? esc("x") : d < 5 === Boolean(esc("y")); }
const r = [
  f1("id", false), f1("id", true), f2("id", false), f3("id", false), f4(2, false),
  f5("id", false, false), f6("id", false), f7("id", false), f8(["id"], false),
  f9("id", false), f10("id", false), f11(" id ", false), f12(2, false), f13(2, false),
];
const want = ["/id", "id", "id/", "(id)", "28", "#id", "<id>", "id-id", "/id", "/id", "/id", "/ id", "-1", "true"];
// f4 = 10*3-2 = 28; f11 = "/" + "id"
want[11] = "/id";
JSON.stringify(r.map(String)) === JSON.stringify(want) ? "ok" : JSON.stringify(r.map(String));
