// Ordinary [[Get]] / [[HasProperty]] continue into a Proxy found on the
// prototype chain; __lookupGetter__ walks proxies through their traps;
// non-configurable accessors reject a changed getter.
const seen: any[] = [];
const p: any = new Proxy({ a: 1 }, {
  get(t: any, k: any, r: any) { seen.push("get:" + String(k)); return Reflect.get(t, k, r); },
  has(t: any, k: any) { seen.push("has:" + String(k)); return Reflect.has(t, k); },
});
const s: any = Object.create(p);
s.own = 2;
const r1 = [s.a, s.own, "a" in s, "own" in s, Reflect.has(s, "a")].join(",");

const root = Object.defineProperty({}, "x", { get: function () { return 7; } });
const mid: any = new Proxy(Object.create(root), {});
const sub: any = Object.create(mid);
const g = sub.__lookupGetter__("x");
const r2 = typeof g === "function" ? g() : "none";

const arr: any = [];
const getter = function () { return 1; };
Object.defineProperty(arr, "0", { get: getter, configurable: false });
let r3 = "ok";
try {
  Object.defineProperty(arr, "0", { get: function () { return 2; } });
  r3 = "no throw";
} catch (e) {
  r3 = (e as any).constructor.name;
}
Object.defineProperty(arr, "0", { enumerable: false });
const stillAccessor = Object.getOwnPropertyDescriptor(arr, "0")!.get === getter;

[r1, seen.join(" "), r2, r3, stillAccessor].join("|");

// expect: 1,2,true,true,true|get:a has:a has:a|7|TypeError|true
