// TypedArray construction and element writes follow the spec's observable
// steps: iterables, array-likes with getters, ToNumber/ToBigInt via valueOf,
// abrupt completions propagate, and from/of are inherited from %TypedArray%.
const out: string[] = [];
const fromIter = new Uint8Array(new Set([3, 4]));
out.push(fromIter.join("-"));
const fromLike = new Int8Array({ length: 2, 0: { valueOf() { return 5; } }, 1: "7" } as any);
out.push(fromLike.join("-"));
try {
  const o: any = {};
  Object.defineProperty(o, "length", { get() { throw new Error("len"); } });
  new Float64Array(o);
  out.push("no throw");
} catch (e: any) { out.push(e.message); }
const t = new Float64Array(1);
try { (t as any)[0] = { valueOf() { throw new Error("vo"); } }; } catch (e: any) { out.push(e.message); }
(t as any)["-0"] = 9;
(t as any)["1.5"] = 9;
out.push(String(t[0]) + "," + Object.keys(t).length);
const TA = Object.getPrototypeOf(Float64Array);
out.push(String(Float64Array.from === TA.from && Uint8Array.of === TA.of));
out.push(Uint8Array.from([1, 2], (x: number) => x * 2).join("-"));
try { new BigInt64Array([1 as any]); } catch (e: any) { out.push(e.name); }
out.join("|");
// expect: 3-4|5-7|len|vo|0,1|true|2-4|TypeError
