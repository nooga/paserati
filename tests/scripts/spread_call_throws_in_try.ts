// A spread call in a try block whose callee throws, in every way a callee can,
// goes to the catch block (paserati#840).
// expect: map:boom from:boom repeat:val undef:TypeError class:TypeError proxy:trap gen:param opt:boom async:boom yield:boom nested:2

const out: string[] = [];
const boom = () => { throw new Error("boom"); };
const val: any = { valueOf() { throw new Error("val"); } };
const o: any = {
  from: Array.from,
  undef: undefined,
  cls: class {},
  proxy: new Proxy(function () {}, { apply() { throw new Error("trap"); } }),
  *gen(a = (() => { throw new Error("param"); })()) {},
};
const args: any[] = [boom], two: any[] = [[1], boom], none: any[] = [], one: any[] = [val];
const f: any = undefined;

try { (null as any).x; } catch (e: any) {}
try { ([1] as any).map(...args); out.push("map:none"); } catch (e: any) { out.push("map:" + e.message); }
try { o.from(...two); out.push("from:none"); } catch (e: any) { out.push("from:" + e.message); }
try { ("a" as any).repeat(...one); out.push("repeat:none"); } catch (e: any) { out.push("repeat:" + e.message); }
try { f(...none); out.push("undef:none"); } catch (e: any) { out.push("undef:" + e.name); }
try { o.cls(...none); out.push("class:none"); } catch (e: any) { out.push("class:" + e.name); }
try { o.proxy(...none); out.push("proxy:none"); } catch (e: any) { out.push("proxy:" + e.message); }
try { o.gen(...none); out.push("gen:none"); } catch (e: any) { out.push("gen:" + e.message); }
try { o?.from(...two); out.push("opt:none"); } catch (e: any) { out.push("opt:" + e.message); }

async function inAsync() {
  await null;
  try { ([1] as any).map(...args); out.push("async:none"); } catch (e: any) { out.push("async:" + e.message); }
}
await inAsync();

function* inGenerator() {
  try { yield 1; ([1] as any).map(...args); out.push("yield:none"); } catch (e: any) { out.push("yield:" + e.message); }
}
for (const _ of inGenerator());

// A caught error in the callback is not the call's.
let n = 0;
const inner: any[] = [() => { try { ([1] as any).map(...args); } catch { n++; } }];
try { ([1, 2] as any).forEach(...inner); } catch { n = -1; }
out.push("nested:" + n);

out.join(" ");
