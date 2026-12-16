// [[Set]] on an object whose prototype is a Proxy runs the proxy's set trap
// with the original receiver; Proxy needs `new`; Proxy.revocable's result
// has enumerable own properties; Object.assign / getOwnPropertyDescriptors
// box a primitive; a symbol write to a sealed object adds nothing.
const log: any[] = [];
const target: any = {};
const proxy: any = new Proxy(target, {
  set(t: any, k: any, v: any, r: any) { log.push(k, v, r === recv); return true; },
});
const recv: any = Object.create(proxy);
recv.prop = "value";
const r1 = log.join(",") + ":" + Object.keys(recv).length;

let r2 = "no";
try { (Proxy as any)({}, {}); } catch (e) { r2 = (e as any).constructor.name; }

const rv = Proxy.revocable({}, {});
const r3 = Object.keys(rv).join("+") + ":" + JSON.stringify((rv.revoke as any).name);

const boxed: any = Object.assign(true as any, { a: 1 });
const r4 = (boxed instanceof Boolean) + ":" + boxed.a;

const r5 = Object.keys(Object.getOwnPropertyDescriptors("ab")).join("+");

const sym = Symbol("s");
const sealed: any = Object.seal({});
let r6 = "added";
try { sealed[sym] = 1; } catch (e) { r6 = (e as any).constructor.name; }

[r1, r2, r3, r4, r5, r6, sealed[sym]].join("|");

// expect: prop,value,true:0|TypeError|proxy+revoke:""|true:1|0+1+length|TypeError|
