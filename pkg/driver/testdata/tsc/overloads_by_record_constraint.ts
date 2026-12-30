// Overloads told apart by the constraint of their type parameter.
declare function en<T extends readonly string[]>(v: T, p?: string): 1;
declare function en<T extends Readonly<Record<string, string | number>>>(v: T, p?: string): "r";
const e3: "r" = en({ q: "x", w: 2 });
const e4: 1 = en(["a"]);
declare function em<T extends readonly string[]>(v: T): 1;
declare function em<T extends Record<string, string | number>>(v: T): "r";
const m3: "r" = em({ q: "x", w: 2 });
em({ q: "x", w: true }); // error
em(5); // error
