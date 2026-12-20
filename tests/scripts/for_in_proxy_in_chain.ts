// skip-typecheck
// expect: own,a,b|viaTrap|a,c|z|nk
function keys(o: any): string {
  const out: string[] = [];
  for (const k in o) out.push(k);
  return out.join(",");
}
// (a) a Proxy further up a plain object's prototype chain
const o = Object.create(new Proxy({ a: 1, b: 2 }, {}));
o.own = 0;
const r1 = keys(o);
// (b) keys supplied only through a getPrototypeOf trap
const r2 = keys(new Proxy({}, { getPrototypeOf() { return { viaTrap: 1 }; } }));
// a key deleted mid-loop is skipped
const t: any = new Proxy({ a: 1, b: 2, c: 3 }, {});
const seen: string[] = [];
for (const k in Object.create(t)) { seen.push(k); delete t.b; }
// a nearer non-enumerable own property shadows the proxy's key
const o5 = Object.create(new Proxy({ a: 1, z: 2 }, {}));
Object.defineProperty(o5, "a", { value: 1, enumerable: false });
const r5 = keys(o5);
// a throwing trap is a catchable exception
let r6 = "";
try { keys(Object.create(new Proxy({ a: 1 }, { ownKeys() { throw new RangeError("nk"); } }))); } catch (e: any) { r6 = e.message; }
[r1, r2, seen.join(","), r5, r6].join("|");
