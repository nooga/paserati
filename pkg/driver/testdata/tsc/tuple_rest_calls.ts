// Calls through a rest parameter of a tuple type, and weak constraints.
declare const f: (...a: [string]) => void; f(5); f(); f("a", 1); f("a");
type Args<T> = unknown extends T ? [p?: T] : [p: T];
interface Rp<T> { send(...a: Args<T>): Rp<T>; prop: (...a: Args<T>) => void }
declare const r: Rp<string>; r.send(5); r.send(); r.send("a", 1); r.send("a"); r.prop(5); r.prop();
declare const u: Rp<unknown>; u.send(5); u.send(); u.send(1, 2);
declare const o: Rp<{ id: string }>; o.send({ id: 5 }); o.send({ id: "a", x: 1 });
declare function g(...a: [string, number?]): void; g("a"); g(1); g("a", "b"); g();
declare function h(...a: [string] | [number, boolean]): void; h("a"); h(1); h(1, true); h(true);
declare function w<S extends { a?: string }>(o: S): S; w(5); w("a"); w({ b: 1 }); w({ a: "" }); w({}); w(() => 1);
declare function w2<S extends { a?: string }>(o: { s: S }): S; w2({ s: 5 }); w2({ s: { b: 1 } }); 
declare function w3<S extends { a?: string }>(o: { s?: S }, n: 1): S; w3({ s: 5 }, 1); w3({ s: { b: 1 } }, 1); 
declare function w4<S extends { a: string }>(o: { s?: S }): S; w4({ s: 5 }); 
