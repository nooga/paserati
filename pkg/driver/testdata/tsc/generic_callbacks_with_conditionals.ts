// A generic function given to a generic parameter: its own parameters are
// found inside the conditional types that wait for them. (After React's
// forwardRef.)
type FC<P> = (props: P) => unknown;
type Props<T extends FC<any>> = T extends FC<infer P> ? P : {};
type WithoutRef<P> = P extends any ? "ref" extends keyof P ? Omit<P, "ref"> : P : P;
type HasRef<P> = "ref" extends keyof P ? 1 : 2;
declare function wrap<P>(c: (props: P) => unknown): (props: P) => unknown;
declare function call<P>(c: (props: P) => unknown): P;
const a = wrap(<T extends FC<any>>(props: WithoutRef<Props<T>>) => null);
const b = wrap(<T extends FC<any>>(props: WithoutRef<T>) => null);
const c = wrap(<T extends FC<any>>(props: HasRef<Props<T>>) => null);
const d = wrap(<T extends FC<any>>(props: HasRef<T>) => null);
const e: 1 = a;
call(<T extends FC<any>>(props: HasRef<Props<T>>) => null);

// Of two generic functions, a parameter only the return type mentions is
// inferred from the other's return type.
let c1: <T>() => T extends { a: 1 } ? 1 : 2 = null! as <T>() => T extends { a: 1 } ? 1 : 2;
let c2: <T>() => T extends { a: 1 } ? 1 : 2 = null! as <T>() => T extends { a: 2 } ? 1 : 2;
let c3: <T>() => T extends `a${string}` ? 1 : 2 = null! as <T>() => T extends `b${string}` ? 1 : 2;
let r1: () => string = null! as <T>() => T;
let r2: () => string = null! as <T extends number>() => T;
let r3: () => { x: string } = null! as <T>() => { x: T };
let r4: <U>() => U = null! as <T>() => T[];
