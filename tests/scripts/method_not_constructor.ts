// no-typecheck
// Methods and accessors (object literal and class) have no [[Construct]]:
// `new` on them throws TypeError, while plain functions and classes still
// construct.
var out = [];
var o = { m() {}, get g() { return 1; } };
try { new o.m(); out.push("no"); } catch (e) { out.push(e.name); }
class C { m() {} static s() {} }
try { new C.prototype.m(); out.push("no"); } catch (e) { out.push(e.name); }
try { new C.s(); out.push("no"); } catch (e) { out.push(e.name); }
function F() { this.v = 1; }
out.push(new F().v, new C() instanceof C);
out.join("|");

// expect: TypeError|TypeError|TypeError|1|true
