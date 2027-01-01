// (typeof x)["a"]["b"] as a type argument.
const dict = { en: { hello: "Hello {name}", n: 1 }, pl: { hello: "x {y}", n: 2 } } as const;
type Up<S extends string> = S extends `${string}{${infer V}}${string}` ? V : never;
type N<S extends number> = S;
type A = Up<(typeof dict)["en"]["hello"]>;
const a: A = "nme";
type B = Up<(typeof dict)["en" | "pl"]["hello"]>;
const b: B = 1;
type C = N<(typeof dict)["en"]["hello"]>;
type D = N<(typeof dict)["en"]["n"]>;
const d: D = 2;
type E = Up<(typeof dict)[keyof typeof dict]["hello"]>;
const e: E = "q";
function f<S extends string>(s: S): Up<S> { return null!; }
const z: 0 = f(dict.en.hello);
type Keys = keyof (typeof dict)["en"];
const k: Keys = "q";
type T = Uppercase<(typeof dict)["en"]["hello"]>;
const t: T = "q";
const arr = ["a", "b"] as const;
type X = Uppercase<(typeof arr)[number]>;
const x: X = 1;
function g() { const loc = { k: "v{w}" } as const; type L = Up<(typeof loc)["k"]>; const l: L = "q"; }
