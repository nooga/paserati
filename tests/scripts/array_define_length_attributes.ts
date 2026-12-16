// ArraySetLength through Object.defineProperty, per-index attributes in
// enumeration, and attribute-aware named-property writes on arrays.
const out: any[] = [];

const a: any = [0, 1, 2, 3];
Object.defineProperty(a, "length", { value: 2 });
out.push(a.length, a[2]);

const b: any = [0, 1, 2];
Object.defineProperty(b, "1", { value: 1, configurable: false });
try { Object.defineProperty(b, "length", { value: 0 }); out.push("no throw"); }
catch (e) { out.push(e instanceof TypeError, b.length); }

try { Object.defineProperty([], "length", { value: -1 }); }
catch (e) { out.push(e instanceof RangeError); }

const c: any = [];
Object.defineProperty(c, "length", { writable: false });
try { Object.defineProperty(c, "0", { value: 1 }); } catch (e) { out.push(e instanceof TypeError); }

const d: any = [];
Object.defineProperty(d, "0", { value: "x", enumerable: false, configurable: true, writable: true });
out.push(Object.keys(d).length, d.propertyIsEnumerable("0"));

const e: any = [];
let seen: any = undefined;
Object.defineProperty(e, "p", { get() { return 12; }, set(v) { seen = v; }, configurable: true });
e.p = 7;
out.push(seen, e.p, e.hasOwnProperty("p"));

out.join(",");

// expect: 2,,true,2,true,true,0,false,7,12,true
