// A conditional type over T["x"] does not distribute.
interface S { z: { o?: "opt" | undefined } } interface Q { z: { o: "opt" } }
type A<T extends S> = T["z"]["o"] extends "opt" ? 1 : 2; const a: null = null! as A<S>; const a2: null = null! as A<Q>;
type B<T> = T extends readonly [...infer P extends S[], infer L extends S] ? L["z"]["o"] extends "opt" ? 1 : 2 : 7; const b: null = null! as B<[S, S]>;
type C<T> = T extends [infer L extends S] ? L["z"]["o"] extends "opt" ? 1 : 2 : 7; const c: null = null! as C<[S]>;
type D<T> = T extends S ? T["z"]["o"] extends "opt" ? 1 : 2 : 7; const d: null = null! as D<S>;
type E<T> = T extends [infer L] ? L extends "opt" ? 1 : 2 : 7; const e: null = null! as E<["opt" | undefined]>;
type F<T> = T extends { z: { o?: infer L } } ? L extends "opt" ? 1 : 2 : 7; const f: null = null! as F<S>;
