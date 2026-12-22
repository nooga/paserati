// expect: 1,1|4,4|5,5|10|11|12|13|13|undefined
// no-typecheck
// Redefining a var global through the global object changes what the
// identifier reads, and the two stay in step afterwards (#789).
const run: (src: string) => any = eval;
const g = globalThis as any;
const out: any[] = [];
const both = () => out.push(run("x789") + "," + g.x789);
run("var x789 = 30");
Object.defineProperty(globalThis, "x789", { value: 1, writable: true, configurable: true, enumerable: false });
both();
run("x789 = 4"); both();
g.x789 = 5; both();
Reflect.defineProperty(globalThis, "x789", { value: 10 }); out.push(run("x789"));
Reflect.set(globalThis, "x789", 11); out.push(run("x789"));
Object.assign(globalThis, { x789: 12 }); out.push(run("x789"));
Object.defineProperties(globalThis, { x789: { value: 13, writable: false } }); out.push(run("x789"));
run("x789 = 14"); out.push(run("x789"));
delete g.x789; out.push(run("typeof x789"));
out.join("|");
