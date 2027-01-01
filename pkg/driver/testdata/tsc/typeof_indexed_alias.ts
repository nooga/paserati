// ReturnType<(typeof x)[K]> and the like.
const A = { add: (text: string) => ({ type: "add", text }), clear: () => ({ type: "clear" }) };
type T0 = ReturnType<typeof A.add>;
declare const a0: T0;
const z0: 0 = a0;
type T1 = typeof A["add"];
declare const a1: T1;
const z1: 0 = a1;
type T2 = (typeof A)["add"];
declare const a2: T2;
const z2: 0 = a2;
type T3 = (typeof A)[keyof typeof A];
declare const a3: T3;
const z3: 0 = a3;
type T4 = ReturnType<(typeof A)["add"]>;
declare const a4: T4;
const z4: 0 = a4;
type T5 = ReturnType<T2>;
declare const a5: T5;
const z5: 0 = a5;
type T6 = ReturnType<T3>;
declare const a6: T6;
const z6: 0 = a6;
type AT = typeof A;
type T7 = ReturnType<AT[keyof AT]>;
declare const a7: T7;
const z7: 0 = a7;
type T8 = ReturnType<AT["add"]>;
declare const a8: T8;
const z8: 0 = a8;
type B = {
	add: (t: string) => 1;
	clear: () => 2;
};
type T9 = ReturnType<B[keyof B]>;
declare const a9: T9;
const z9: 0 = a9;
type T10 = ReturnType<B["add"]>;
declare const a10: T10;
const z10: 0 = a10;
declare const F: {
	add: (t: string) => 1;
	clear: () => 2;
};
type T11 = ReturnType<(typeof F)[keyof typeof F]>;
declare const a11: T11;
const z11: 0 = a11;
function fn() { const L = { k: (x: number) => "s" }; type T = ReturnType<(typeof L)["k"]>; const z: 0 = null! as T; }
