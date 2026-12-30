// Two type parameters inferred from one template of type parameters.
type Registry = { a: { a1: {} }; b: { b1: {} }; };
type Keyof<T> = keyof T & string;
declare function f1<S extends Keyof<Registry>, E extends Keyof<Registry[S]>>(eventPath: `${S}:${E}`): void;
function f2<S2 extends Keyof<Registry>, E2 extends Keyof<Registry[S2]>>(scope: S2, event: E2) { f1(`${scope}:${event}`); }
f1("a:a1"); f1("a:b1");
