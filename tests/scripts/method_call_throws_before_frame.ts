// A callee that throws before its body runs, called as a method in a try block,
// and construction of a bound function with spread arguments.
// expect: class:TypeError gen:param proxy:trap bound:1,2,3 boundthrow:ctor native:TypeError notctor:TypeError

const out: string[] = [];
const o: any = {
  cls: class {},
  *gen(a = (() => { throw new Error("param"); })()) {},
  proxy: new Proxy(function () {}, { apply() { throw new Error("trap"); } }),
};
try { (null as any).x; } catch (e: any) {}
try { o.cls(); out.push("class:none"); } catch (e: any) { out.push("class:" + e.name); }
try { o.gen(); out.push("gen:none"); } catch (e: any) { out.push("gen:" + e.message); }
try { o.proxy(); out.push("proxy:none"); } catch (e: any) { out.push("proxy:" + e.message); }

class C { a: any[]; constructor(...a: any[]) { if (a.length > 3) throw new Error("ctor"); this.a = a; } }
const B: any = (C as any).bind(null, 1);
const two: any[] = [2, 3], many: any[] = [2, 3, 4], five: any[] = [5], none: any[] = [];
out.push("bound:" + new B(...two).a.join());
try { new B(...many); out.push("boundthrow:none"); } catch (e: any) { out.push("boundthrow:" + e.message); }
const M: any = (Map as any).bind(null);
try { new M(...five); out.push("native:none"); } catch (e: any) { out.push("native:" + e.name); }
const notCtor: any = [].map.bind([]);
try { new notCtor(...none); out.push("notctor:none"); } catch (e: any) { out.push("notctor:" + e.name); }

out.join(" ");
