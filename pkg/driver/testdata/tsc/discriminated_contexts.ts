declare function never(value: never): never;
type A = { type: 1 }; type B = { type: 2 };
function f1(value: Partial<A | B>) {
    if (value.type !== undefined) {
        switch (value.type) { case 1: break; case 2: break; default: never(value.type); }
    }
}
function f2(value: Partial<A> | Partial<B>) {
    if (value.type !== undefined) {
        switch (value.type) { case 1: break; case 2: break; default: never(value.type); const z: 5 = value; }
    }
}
function f3(value: A | B) {
}
function f4(value: { type?: 1 } | { type?: 2 }) {
    if (value.type === undefined) return;
    if (value.type === 1) return;
    if (value.type === 2) return;
    never(value.type);
}
