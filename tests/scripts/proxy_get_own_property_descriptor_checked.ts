// expect: ok

// The result of a proxy's getOwnPropertyDescriptor trap is checked against the
// target (#805). Each expected value is what Node gives.
const failures: string[] = [];
const show = (d: any) => d && Object.keys(d).map(k => k + ":" + (typeof d[k] === "function" ? "f" : String(d[k]))).join();
function check(name: string, target: any, result: any, want: string, op: (p: any) => any = p => show(Object.getOwnPropertyDescriptor(p, "a"))) {
  let got: string;
  try {
    got = String(op(new Proxy(target, { getOwnPropertyDescriptor: () => result })));
  } catch (e: any) {
    got = e.name;
  }
  if (got !== want) failures.push(`${name}: got ${got}, want ${want}`);
}
const f = () => 1, g = () => 2;
const def = (d: any) => Object.defineProperty({}, "a", d);
const frozen = Object.freeze({ a: 1 });

check("frozen, configurable", frozen, { value: 2, configurable: true }, "TypeError");
check("frozen, other value", frozen, { value: 2, enumerable: true, writable: false, configurable: false }, "TypeError");
check("frozen, same", frozen, { value: 1, enumerable: true }, "value:1,writable:false,enumerable:true,configurable:false");
check("frozen, not enumerable", frozen, { value: 1 }, "TypeError");
check("frozen, writable", frozen, { value: 1, enumerable: true, writable: true }, "TypeError");
check("frozen, accessor", frozen, { get: f, enumerable: true }, "TypeError");
check("frozen, undefined", frozen, undefined, "TypeError");
check("missing on frozen", Object.freeze({}), { value: 1, configurable: true }, "TypeError");
check("missing on frozen, undefined", Object.freeze({}), undefined, "undefined");
check("not extensible, undefined", Object.preventExtensions({ a: 1 }), undefined, "TypeError");
check("completed", {}, { configurable: true }, "value:undefined,writable:false,enumerable:false,configurable:true");
check("completed accessor", {}, { get: f, configurable: true }, "get:f,set:undefined,enumerable:false,configurable:true");
check("missing, not configurable", {}, { value: 1 }, "TypeError");
check("configurable, reported not", { a: 1 }, { value: 1 }, "TypeError");
check("configurable, anything goes", { a: 1 }, { get: f, configurable: true }, "get:f,set:undefined,enumerable:false,configurable:true");
check("writable, reported not", def({ value: 1, writable: true }), { value: 1, writable: false }, "TypeError");
check("writable, other value", def({ value: 1, writable: true }), { value: 2, writable: true }, "value:2,writable:true,enumerable:false,configurable:false");
check("accessor, same", def({ get: f }), { get: f }, "get:f,set:undefined,enumerable:false,configurable:false");
check("accessor, other getter", def({ get: f }), { get: g }, "TypeError");
check("accessor, data", def({ get: f }), { value: 1 }, "TypeError");
check("NaN", def({ value: NaN }), { value: NaN }, "value:NaN,writable:false,enumerable:false,configurable:false");
check("zeros", def({ value: 0 }), { value: -0 }, "TypeError");
check("number", {}, 1, "TypeError");
check("null", {}, null, "TypeError");
check("function", {}, Object.assign(() => 1, { configurable: true, value: 3 }), "value:3,writable:false,enumerable:false,configurable:true");
check("inherited fields", {}, Object.create({ configurable: true, value: 3 }), "value:3,writable:false,enumerable:false,configurable:true");
check("getter not callable", {}, { get: 1, configurable: true }, "TypeError");
check("mixed", {}, { get: f, value: 1, configurable: true }, "TypeError");
check("array length", [1], { value: 5, writable: true, configurable: true }, "TypeError", p => Object.getOwnPropertyDescriptor(p, "length"));
check("function target", function () {}, { value: 5, writable: true }, "TypeError", p => Object.getOwnPropertyDescriptor(p, "prototype2"));
check("proxy of proxy", new Proxy(frozen, {}), { value: 2, configurable: true }, "TypeError");

const bad = { value: 2, configurable: true };
const s = Symbol("s");
check("symbol", Object.freeze({ [s]: 1 }), bad, "TypeError", p => Object.getOwnPropertyDescriptor(p, s));
check("Reflect", frozen, bad, "TypeError", p => Reflect.getOwnPropertyDescriptor(p, "a"));
check("hasOwn", frozen, bad, "TypeError", p => Object.hasOwn(p, "a"));
check("hasOwnProperty", frozen, bad, "TypeError", p => Object.prototype.hasOwnProperty.call(p, "a"));
check("keys", frozen, bad, "TypeError", p => Object.keys(p));
check("spread", frozen, bad, "TypeError", p => ({ ...p }));
check("rest", frozen, bad, "TypeError", p => { const { ...r } = p; return r; });
check("assign", frozen, bad, "TypeError", p => Object.assign({}, p));
check("for-in", frozen, bad, "TypeError", p => { for (const k in p) return k; });
check("no key", {}, undefined, "undefined", p => (Object.getOwnPropertyDescriptor as any)(p));
failures.join("\n") || "ok";
