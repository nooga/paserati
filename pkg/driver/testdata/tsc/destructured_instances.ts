// Patterns over Promise.withResolvers and other instances of generics.
const { promise, resolve } = Promise.withResolvers<number>();
resolve(1);
promise.then(x => x.toFixed());
const a: null = resolve;
const b: null = promise;
interface G<T> {
	v: T;
	f: (t: T) => void;
	o?: T;
}
declare function mk<T>(): G<T>;
const { v, f, o } = mk<number>();
f(1);
v.toFixed();
const c: null = o;
let { v: v2, ...rest } = mk<string>();
rest.f("a");
v2.trim();
const { promise: { then } } = Promise.withResolvers<number>();
function h({ v, f }: G<number>) { f(v); }
const { data } = await Promise.resolve({ data: 1 });
data.toFixed();
const [p] = [mk<number>()];
const { v: v3 } = p;
v3.toFixed();
export {};
