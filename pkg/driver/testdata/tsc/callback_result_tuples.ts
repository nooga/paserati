// Array literals returned to a parameter constrained to arrays.
declare function all<T extends readonly unknown[]>(fn: () => T): { [K in keyof T]: [T[K], undefined] | [undefined, Error] };
declare function id<T extends readonly unknown[]>(fn: () => T): T;
declare function idv<T extends readonly unknown[]>(v: T): T;
const [a1, a2] = id(() => [1, "a"]);
const n1: number = id(() => [1, "a"]);
const [[x1, x2], [y1, y2]] = all(() => [1, "a"]);
const n2: number = all(() => [1, "a"]);
const n3: number = idv([1, "a"]);
const n4: number = all(() => [1, "a"] as const);
const n5: number = all(() => [Promise.resolve(1), Promise.resolve("a")] as const);
const [[z1]] = all(() => [Promise.resolve(1), Promise.resolve("a")] as const);
