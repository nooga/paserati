declare function never(value: never): never;
const enum E { bar1 = 1, bar2 = 2 }
enum F { a, b }
type A = { type: E.bar1 }; type B = { type: E.bar2 };
function f1(value: Partial<A | B>) {
    if (value.type !== undefined) {
        switch (value.type) { case E.bar1: break; case E.bar2: break; default: never(value.type); }
    }
}
function f2(value: A | B) {
    const t = value.type;
    switch (t) { case E.bar1: break; case E.bar2: break; default: never(t); }
}
function f3(value: { type?: E }) {
    if (value.type !== undefined) {
        switch (value.type) { case E.bar1: break; case E.bar2: break; default: never(value.type); }
    }
}
function f4(value: { type: F.a | F.b }) {
        switch (value.type) { case F.a: break; case F.b: break; default: never(value.type); }
}
function f5(value: { type: F.a } | { type: F.b, q?: 1 }) {
        if (value.type === F.a) return 1; if (value.type === F.b) return 2; never(value);
}
function f6(value: { type?: F.a } | { type?: F.b, q?: 1 }) {
   if (value.type !== undefined) {
        if (value.type === F.a) return 1; const z: never = value.type; if (value.type === F.b) return 2; never(value.type);
   }
}
function f7(value: { type?: 1 } | { type?: 2, q?: 1 }) {
   if (value.type !== undefined) {
        switch (value.type) { case 1: break; default: const z: never = value.type; }
   }
}
