// A callback's result, not the constraint, infers the parameter.
interface Some { _z: { output: unknown } }
interface Str { _z: { output: string }; s: string }
interface Lazy<T extends Some> { _z: { output: T["_z"]["output"] }; inner: T }
interface Plain<T> { inner: T }
declare function str(): Str;
declare const sv: Str;
declare function lazy<T extends Some>(getter: () => T): Lazy<T>;
declare function plain<T>(getter: () => T): Plain<T>;
declare function direct<T extends Some>(v: T): Lazy<T>;
const a = lazy(() => str());
const a1: number = a;
const a2: number = a.inner;
const a3: number = a._z.output;
const b1: number = plain(() => str());
const c1: number = direct(sv);
const d1: number = lazy(str);
const e1: number = lazy((): Str => str());
const f = (() => lazy(() => str()))();
const f1: number = f;
