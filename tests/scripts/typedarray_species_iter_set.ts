// %TypedArray%.prototype methods follow the spec's observable order:
// map creates its species result before calling back, slice re-checks
// bounds after the species constructor, iterators are %ArrayIteratorPrototype%
// objects that throw once the view goes out of bounds, and set() converts
// array-like elements one at a time with ToNumber.
const log: string[] = [];
const ta: any = new Uint8Array([1, 2, 3]);
let ctorReads = 0;
Object.defineProperty(ta, "constructor", { get() { ctorReads++; log.push("ctor"); return Uint8Array; } });
ta.map((x: number) => { log.push("cb" + x); return x * 2; });
const r1 = log.join(",") + ":" + ctorReads;
const it = new Int8Array([7]).values();
const r2 = Object.getPrototypeOf(it) === Object.getPrototypeOf([].values());
const rab = new ArrayBuffer(4, { maxByteLength: 8 } as any);
const view = new Uint8Array(rab, 2, 2);
const vit = view.values();
(rab as any).resize(2);
let r3 = "no throw";
try { vit.next(); } catch (e: any) { r3 = e.name; }
const target = new Float64Array(3);
target.set({ length: 2, 0: { valueOf() { return 4; } }, 1: "5" } as any, 1);
const r4 = target.join("-");
const r5 = new Uint8Array([1, 2, 3, 4]).slice(1, 3).join("-");
[r1, r2, r3, r4, r5].join("|");
// expect: ctor,cb1,cb2,cb3:1|true|TypeError|0-4-5|2-3
