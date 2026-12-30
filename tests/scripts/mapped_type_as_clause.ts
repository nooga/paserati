// expect: getName,1,3,2
// The `as` clause of a mapped type names its members.
type Getters<T> = { [K in keyof T as `get${Capitalize<string & K>}`]: () => T[K] };
interface Person { name: string; readonly id: number; age?: number }
const g: Getters<Person> = { getName: () => "getName", getId: () => 1 };
const nm: string = g.getName();

// never drops a key; modifiers come from the original one.
type Drop<T, U> = { [K in keyof T as T[K] extends U ? never : K]: T[K] };
const d: Drop<Person, string> = { id: 1 };

// Keys that are not property names, named by the clause.
type Handlers<T extends { kind: string }> = { [E in T as E["kind"]]: (e: E) => number };
type Shape = { kind: "circle"; r: number } | { kind: "square"; x: number };
const h: Handlers<Shape> = { circle: c => c.r, square: s => s.x };

// Several names for one key, and a mapping of an array's members.
type Both<T> = { [K in keyof T as K | `${string & K}Changed`]: T[K] };
const b: Both<{ a: number }> = { a: 1, aChanged: 2 };
type Same<T extends unknown[]> = { [K in keyof T as K]: T[K] };
function len(xs: unknown[]): number { return xs.length; }
declare function same<T extends unknown[]>(t: T): Same<T>;
type Tagged = { [K in "a" | "b"]: `x${K}` };
const t: Tagged = { a: "xa", b: "xb" };
function use(x: Same<number[]>) { return len(x); }

[nm, d.id, h.circle({ kind: "circle", r: 3 }), b.aChanged].join(",");
