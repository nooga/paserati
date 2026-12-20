// expect: ok
const log: string[] = [];
const t: any = { a: 1, b: 2 };
Object.defineProperty(t, "h", { value: 1, enumerable: false });
const p = new Proxy(t, {
  ownKeys(x) { log.push("ownKeys"); return Reflect.ownKeys(x); },
  getOwnPropertyDescriptor(x, k) { log.push("gopd:" + String(k)); return Reflect.getOwnPropertyDescriptor(x, k); },
});
const ks: string[] = [];
for (const k in p) ks.push(k);

const plain: string[] = [];
for (const k in new Proxy({ x: 1, y: 2 }, {})) plain.push(k);

// ownKeys trap supplies the keys; getOwnPropertyDescriptor filters them
const filtered = new Proxy({ q: 1, r: 2, s: 3 }, {
  ownKeys() { return ["q", "r", "s"]; },
  getOwnPropertyDescriptor(x: any, k: string) {
    return k === "r" ? undefined : { value: x[k], enumerable: true, configurable: true };
  },
});
const fk: string[] = [];
for (const k in filtered) fk.push(k);

const arr: string[] = [];
for (const k in new Proxy([5, 6], {})) arr.push(k);

// clone-style copy loop (postcss Node#clone)
const src = new Proxy({ prop: "p", value: "v" }, {});
const copy: any = {};
for (const i in src) copy[i] = (src as any)[i];

const checks = [
  ks.join() === "a,b", log.slice(0, 4).join() === "ownKeys,gopd:a,gopd:b,gopd:h", // enumeration phase; the per-key re-check then asks gopd again
  plain.join() === "x,y", fk.join() === "q,s", arr.join() === "0,1",
  copy.prop === "p" && copy.value === "v",
];
checks.every((c) => c) ? "ok" : JSON.stringify([ks, log, plain, fk, arr, copy]);
