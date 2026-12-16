// Array.prototype methods box a primitive this and read length/elements
// through the prototype chain; reduce seeds from the first present element;
// Object.defineProperties converts every descriptor before defining any.
const out: any[] = [];
(Boolean.prototype as any)[0] = "b0";
(Boolean.prototype as any).length = 1;
let boxed = false;
Array.prototype.forEach.call(false, (v: any, i: any, o: any) => { boxed = o instanceof Boolean && v === "b0"; });
out.push(boxed);
delete (Boolean.prototype as any)[0];
delete (Boolean.prototype as any).length;

function Con(this: any) {}
Con.prototype = { length: 2 };
const child = new (Con as any)();
child[0] = 12; child[1] = 11; child[2] = 9;
out.push(Array.prototype.every.call(child, (v: any) => v > 10));

const holey: any = [, , 3, , 5];
out.push(holey.reduce((a: any, b: any) => a + b), holey.reduceRight((a: any, b: any) => a + b));
try { new Array(3).reduce((a: any) => a); out.push("no throw"); } catch (e) { out.push((e as any).constructor.name); }

function Foo() {}
Foo.prototype = [7];
out.push((new (Foo as any)() as any).reduce((a: any) => a));

const target: any = {};
try { Object.defineProperties(target, { a: { value: 1 }, b: 5 } as any); } catch (e) { out.push((e as any).constructor.name, "a" in target); }

Object.defineProperty(Array.prototype, "0", { get() { return "proto"; }, configurable: true });
const own: any = [];
Object.defineProperty(own, "0", { get() { return "own"; }, configurable: true });
out.push(own[0], [1].concat([]).length);
delete (Array.prototype as any)[0];

out.join(",");

// expect: true,true,8,8,TypeError,7,TypeError,false,own,1
