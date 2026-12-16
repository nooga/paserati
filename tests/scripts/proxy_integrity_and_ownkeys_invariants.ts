// Object.freeze/seal on a Proxy run SetIntegrityLevel through its traps;
// [[OwnPropertyKeys]] invariants hold for symbol keys too; traps are read
// with an observable [[Get]]; Object.prototype's prototype is immutable.
const out: any[] = [];
const caught = (f: () => any) => { try { f(); return "ok"; } catch (e) { return (e as any).constructor.name; } };

out.push(caught(() => Object.freeze(new Proxy({}, { preventExtensions() { return false; } }))));

const log: string[] = [];
const p = new Proxy({ a: 1 }, {
  defineProperty(t: any, k: any, d: any) { log.push("define:" + String(k)); return Reflect.defineProperty(t, k, d); },
});
Object.seal(p);
out.push(log.join("|"), Object.isSealed(p));

const sym = Symbol("s");
const target: any = {};
Object.defineProperty(target, sym, { value: 1, configurable: false });
out.push(caught(() => Object.getOwnPropertyNames(new Proxy(target, { ownKeys() { return []; } }))));

const gets: string[] = [];
const handler = { get getOwnPropertyDescriptor() { gets.push("gOPD"); return undefined; } };
Object.keys(new Proxy({ x: 1 }, handler));
out.push(gets.length);

out.push(caught(() => Object.setPrototypeOf(Object.prototype, {})));
out.push(Reflect.setPrototypeOf(Object.prototype, {}));
out.push(Object.setPrototypeOf(1 as any, null));

// Reflect.defineProperty: a false [[DefineOwnProperty]] is false, an
// abrupt completion propagates.
const frozen = Object.freeze({ k: 1 });
out.push(Reflect.defineProperty(frozen, "k", { value: 2 }));
out.push(caught(() => Reflect.defineProperty({}, "k", { get enumerable() { throw new RangeError("x"); } } as any)));

out.join(",");

// expect: TypeError,define:a,true,TypeError,1,TypeError,false,1,false,RangeError
