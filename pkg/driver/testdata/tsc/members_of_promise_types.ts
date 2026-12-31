// A member type of an instantiated Promise.
declare class L<T> { get then(): Promise<T>["then"]; get catch(): Promise<T>["catch"]; }
declare class M { get then(): Promise<string>["then"]; }
declare const l: L<number>, m: M;
const a: 1 = l.then;
const b: 1 = m.then;
l.then(z => z.nope);
l.then(z => z.toFixed());
m.then(z => z.nope);
m.then(z => z.length);
m.then(1);
async function f() { (await l).nope; (await l).toFixed(); (await m).nope; }
