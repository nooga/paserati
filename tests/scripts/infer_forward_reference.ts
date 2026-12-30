// expect: ok
// What a conditional infers from, or holds an infer in, may name generics
// declared further down and parameters to be replaced.
type ValueOf<O> = O extends Input<infer T> ? T : never;
interface Sub<T> { v: T }
type Input<T> = Sub<T> | Sub<never>;
declare function from<O extends Input<any>>(o: O): ValueOf<O>;

// The object pattern mentions X besides its infer.
type Hold<T, X> = T extends { a: infer U; b: X } ? U : 0;
const no: Hold<{ a: 1; b: 2 }, 3> = 0;
const yes: Hold<{ a: 1; b: 2 }, 2> = 1;

// keyof of an inferred tuple waits for it; S is replaced in a rest parameter.
type Swap<M, S> = M extends string ? S : M extends (...args: infer P) => infer R ? (...args: { [K in keyof P]: Swap<P[K], S> }) => Swap<R, S> : M;
declare const f: Swap<(a: string, b: number) => string, boolean>;
type Arrays<F> = F extends (...a: infer P) => any ? { [K in keyof P]: P[K][] } : never;
const arrays: Arrays<(a: string, b: number) => void> = [["a"], [1]];
function check(o: Sub<string>) {
  const s: string = from(o);
  const g: (x: boolean, y: number) => boolean = f;
}
arrays[0][0] === "a" && no === 0 ? "ok" : "bad";
