// The parameters of a generic function captured by a rest parameter.
declare function wrap<X>(x: X): { x: X };
declare function call<A extends unknown[], T>(x: { x: (...args: A) => T }, ...args: A): T;
declare function call2<A extends unknown[], T>(x: (...args: A) => T, ...args: A): T;
const l1 = call(wrap(<T>(x: T) => x), 1);
const l2 = call({ x: <T>(x: T) => x }, 1);
const l3 = call2(<T>(x: T) => x, 1);
const l7: 1 = call2((x: string) => x, "a");
