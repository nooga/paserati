// expect: 7
// `(() => T)` as a return type does not swallow the arrow of the function,
// `<<` can open type arguments, and a rest type may be parenthesized.
const later = <T,>(value: T): (() => T) => () => value;
const plain = (): (() => number) => () => 1;
type R = ReturnType<<T>(x: T) => number>;
const list: Array<<T>(x: T) => T> = [];
function pick<T>(f: T): T { return f; }
const id = pick<<T>(x: T) => T>(x => x);
type Args<F> = F extends (...args: (infer A)) => void ? A : never;
const args: Args<(a: number) => void> = [1];
interface HasRest { m(...args: any[]): void; n: number }
const T = 1;
const shifted = 1 << T;
later(3 as R)() + list.length + plain()() + id(1) + shifted;
