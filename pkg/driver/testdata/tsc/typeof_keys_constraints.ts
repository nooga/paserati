// Constraints over keyof typeof of a constant declared with functions in it.
export {};
const h4 = { a: (x: number) => x };
type H4 = typeof h4;
function d4<K extends keyof H4>(k: K): H4[K] { return h4[k]; }
d4("a")(1).toFixed();
const h6 = { a: (x: number) => x };
type H6 = typeof h6;
function d6(k: keyof H6): void { }
d6("a");
d6("b");
const h7 = { a: (x: number) => x };
function d7<K extends keyof typeof h7>(k: K): (typeof h7)[K] { return h7[k]; }
d7("a")(1).toFixed();
const h8 = { a: (x: number) => x };
type H8 = keyof typeof h8;
function d8<K extends H8>(k: K): void { }
d8("a");
d8("b");
