// A proxy is a constructor iff its target is; [[Construct]] goes through
// the trap or the (possibly proxied) target. ToPropertyKey propagates a
// throwing toString; Array.prototype.toString falls back to
// Object.prototype.toString when join isn't callable.
const out: any[] = [];
const Target = new Proxy(function () {}, {
  construct(_t: any, args: any[], nt: any) { return { sum: args[0] + args[1], nt }; },
});
const P: any = new Proxy(Target, {});
const NT = function () {};
const r = Reflect.construct(P, [3, 4], NT);
out.push(r.sum, r.nt === NT, new P(1, 2).sum);
class C {}
const PC: any = new Proxy(C, {});
out.push(new PC() instanceof C);

const badKey = { toString() { throw new RangeError("k"); } };
for (const f of [() => Reflect.get({}, badKey as any), () => Reflect.has({}, badKey as any), () => Reflect.defineProperty({}, badKey as any, {})]) {
  try { f(); out.push("no throw"); } catch (e) { out.push((e as any).constructor.name); }
}
out.push(Array.prototype.toString.call({ join: 1 }), Reflect.apply((...a: any[]) => a.length, null, { length: 2 }));
out.join(",");

// expect: 7,true,3,true,RangeError,RangeError,RangeError,[object Object],2
