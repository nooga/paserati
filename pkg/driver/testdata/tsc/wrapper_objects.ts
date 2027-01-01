const a = new Number(1); a.zz; a.toFixed(); const n: number = a; 
const b = new Boolean(0); b.valueOf().zz; const bb: boolean = b; if (b) {}
const o = new Object(); o.zz; o.toString(); const o2 = new Object({ a: 1 }); o2.a; Object(1).a;
const f = new Function("a", "b", "return a"); f(1, 2); f.zz; f.call(null); const g: (x: number) => number = f; Function("a")();
a + 1; a * 2; a === 1; typeof a === "object"; Number("1").zz; String(1).zz; Boolean(1).zz; class N extends Number { q = 1; } new N(1).toFixed(); class E2 extends Object { r = 1 } new E2().r;
class S2 extends String { up() { return this.toUpperCase(); } } new S2("a").up().zz; class F2 extends Function { } new F2("a");
const e: 5 = new Error("x").message; const obj: Object = new Object();
